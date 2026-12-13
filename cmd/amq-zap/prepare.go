package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// planAbsentEntry is the digest sentinel for a side of a tuple that does not
// exist. It mirrors the plan package's absent marker.
const planAbsentEntry = "absent"

// realPreparer builds the staged generation and the canonical plan for one
// destination transaction. It runs only on the prepared request, after Offer
// has read the artifact bytes into the private staging directory. It performs
// no install: activation moves the verified bytes into place later.
type realPreparer struct {
	slot zapslot.Slot
}

// newRealPreparer wires the production prepare seam for one destination slot.
func newRealPreparer(slot zapslot.Slot) *realPreparer {
	return &realPreparer{slot: slot}
}

// Prepare implements destinationPreparer. The plan embeds id's nonce, digest
// and epoch so the durable plan, the prepared journal record and activation
// agree. It returns the sha256 of the canonical plan bytes written to
// <control>/plans/<tx>.json. A refusal preserves the staged evidence.
func (p *realPreparer) Prepare(ctx context.Context, id prepareIdentity, staging string, artifacts []zaptx.Artifact) (string, error) {
	if p.slot.Root == "" || p.slot.Control == "" || !zaptx.ValidTx(id.Tx) {
		return "", zaptx.ErrConflict
	}
	// The first artifact is the root archive; the rest are worktree exports in
	// committed scope order.
	if len(artifacts) == 0 || artifacts[0].Name != "root" {
		return "", errors.New("PROTO_MISMATCH: prepare requires the root archive first")
	}
	rootArtifact := filepath.Join(staging, "artifact-root")
	_, begin, _, _, err := zaptx.DestinationEvidence(p.slot.Root, id.Tx)
	if err != nil {
		return "", err
	}

	var planDigest string
	err = zapgate.WithTransferFamily(p.slot.Root, func(b, c *fsq.DeliveryRoot, m zapgate.Marker, g zapgate.Gate) error {
		incoming, err := readIncomingManifest(rootArtifact)
		if err != nil {
			return err
		}
		if incoming.Env != m.Env {
			return errors.New("DESTINATION_LINEAGE_MISMATCH: incoming manifest is for a different environment")
		}

		beforeFree, err := availableBytes(b.Base())
		if err != nil {
			return err
		}

		// 1. Lineage. The destination is held in the transfer fence. A fresh
		// slot has an empty portable tree; a return has parked state whose last
		// seal the incoming manifest must name. Scan the parked portable state
		// without requiring emptiness, then classify.
		parked, err := familyManifest(b, m, false)
		if err != nil {
			return err
		}
		fresh := begin.Epoch == 1 && begin.Predecessor == strings.Repeat("0", 64)
		if incoming.Incarnation != begin.SrcSlot || m.Incarnation != begin.DstSlot {
			return errors.New("DESTINATION_LINEAGE_MISMATCH: manifest and durable begin name different slot incarnations")
		}
		if !fresh {
			// The retained previous source seal is required before a return can
			// prove that every parked entry and worktree is unchanged.
			return errors.New("PARKED_DIVERGED: retained previous source seal evidence is unavailable")
		}

		// Refuse unsettled parked state before staging anything: a non-empty
		// parked inbox/tmp or receipts-pending means the seal did not capture a
		// clean portable tree.
		if err := refuseUnsettledParked(b); err != nil {
			return err
		}

		plan, err := buildRootPlan(b, c, id, parked, incoming, rootArtifact)
		if err != nil {
			return err
		}

		// Durability and fit: fsync the staged tree bottom-up, then prove the
		// staged bytes fit with 10% headroom and that each stage dir shares its
		// target's filesystem.
		if err := syncStagedTree(b, stageRel(id.Tx, "stage", "")); err != nil {
			return err
		}
		if err := requireSameDevice(filepath.Join(b.Base(), "meta", "zap", id.Tx), b.Base()); err != nil {
			return err
		}
		// A18: each non-waived sealed handoff must be present in that root and
		// seat's incoming mail.
		if err := verifyHandoffs(incoming); err != nil {
			return err
		}

		// Worktrees are staged and recorded by the worktree plan builder.
		worktrees, err := p.buildWorktreePlans(ctx, id, staging, artifacts[1:])
		if err != nil {
			return err
		}
		plan.Worktrees = worktrees
		if err := requireFreeSpace(b.Base(), beforeFree); err != nil {
			return err
		}

		digest, err := writePlan(c, id.Tx, plan)
		if err != nil {
			return err
		}
		planDigest = digest
		return nil
	})
	if err != nil {
		return "", err
	}
	return planDigest, nil
}

// readIncomingManifest verifies and reads the staged root archive.
func readIncomingManifest(rootArtifact string) (*zapstate.Manifest, error) {
	f, err := os.Open(rootArtifact)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	m, _, err := zapstate.Read(f, nil)
	if err != nil {
		return nil, err
	}
	return m, nil
}

// entryTarget is the slot-relative portable path a manifest entry installs to.
func entryTarget(e zapstate.Entry) string {
	if e.Root == "base" {
		return e.Path
	}
	// A session root's entries live under its session directory.
	return strings.TrimPrefix(e.Root, "session/") + "/" + e.Path
}

// stageRel returns the root-relative staged or displaced path for one target.
func stageRel(tx, kind, target string) string {
	return filepath.Join("meta", "zap", tx, kind, target)
}

// buildRootPlan classifies parked and incoming portable entries into the op
// table and stages the incoming bytes under meta/zap/<tx>/stage. Root entry
// tuples are queue files; the transaction layer executes the renames at
// activation, so Stage and Displaced are root-relative paths that activation
// re-digests on the same delivery root.
func buildRootPlan(b, c *fsq.DeliveryRoot, id prepareIdentity, parked, incoming *zapstate.Manifest, rootArtifact string) (*zaptx.Plan, error) {
	parkedByTarget := map[string]zapstate.Entry{}
	for _, e := range parked.Entries {
		parkedByTarget[entryTarget(e)] = e
	}
	incomingByTarget := map[string]zapstate.Entry{}
	for _, e := range incoming.Entries {
		incomingByTarget[entryTarget(e)] = e
	}

	// Stage changed incoming entries before computing final digests. Unchanged
	// content stays at its target and needs no duplicate staged copy.
	changed := *incoming
	changed.Entries = nil
	parkedContent := map[string]string{}
	for _, entry := range parked.Entries {
		parkedContent[entryTarget(entry)] = entry.SHA256
	}
	for _, entry := range incoming.Entries {
		if parkedContent[entryTarget(entry)] != entry.SHA256 {
			changed.Entries = append(changed.Entries, entry)
		}
	}
	if err := stageIncomingBytes(b, id.Tx, rootArtifact, parked, &changed); err != nil {
		return nil, err
	}

	targets := map[string]bool{}
	for t := range parkedByTarget {
		targets[t] = true
	}
	for t := range incomingByTarget {
		targets[t] = true
	}
	ordered := make([]string, 0, len(targets))
	for t := range targets {
		ordered = append(ordered, t)
	}
	sort.Strings(ordered)

	plan := &zaptx.Plan{
		Version: zaptx.PlanVersion,
		Tx:      id.Tx,
		Digest:  id.Digest,
		Nonce:   id.Nonce,
		Epoch:   id.Epoch,
		Entries: []zaptx.PlanEntry{},
	}

	for _, target := range ordered {
		if err := checkTargetSafety(target); err != nil {
			return nil, err
		}
		parkedEntry, hasParked := parkedByTarget[target]
		incomingEntry, hasIncoming := incomingByTarget[target]

		prior := planAbsentEntry
		if hasParked {
			d, err := zaptx.DigestPlanPath(b, target)
			if err != nil {
				return nil, err
			}
			prior = d
		}
		final := planAbsentEntry
		stage := ""
		if hasIncoming {
			stage = stageRel(id.Tx, "stage", target)
			d, err := zaptx.DigestPlanPath(b, stage)
			if err != nil {
				return nil, err
			}
			final = d
		}

		// Keep compares raw record content (the manifest SHA-256), because the
		// plan digest is path-qualified and so differs between the target and
		// the staged copy of identical bytes. A keep records the target-path
		// digest on both sides; activation checks the target against it.
		sameContent := hasParked && hasIncoming && parkedEntry.SHA256 == incomingEntry.SHA256

		switch {
		case sameContent:
			// keep: unchanged identity, no staging paths.
			plan.Entries = append(plan.Entries, zaptx.PlanEntry{
				Op: "keep", Target: target, Prior: prior, Final: prior,
			})
		case !hasParked && hasIncoming:
			// place: stage -> target.
			plan.Entries = append(plan.Entries, zaptx.PlanEntry{
				Op: "place", Target: target, Stage: stage, Prior: prior, Final: final,
			})
		case hasParked && !hasIncoming:
			// delete: displace target -> displaced.
			plan.Entries = append(plan.Entries, zaptx.PlanEntry{
				Op: "delete", Target: target,
				Displaced: stageRel(id.Tx, "displaced", target),
				Prior:     prior, Final: final,
			})
		default:
			// replace: displace target -> displaced, then place stage -> target.
			plan.Entries = append(plan.Entries, zaptx.PlanEntry{
				Op: "place", Target: target, Stage: stage,
				Displaced: stageRel(id.Tx, "displaced", target),
				Prior:     prior, Final: final,
			})
		}
	}
	return plan, nil
}

// stageIncomingBytes reads the root archive and writes each incoming entry's
// verified bytes to its root-relative staged path under meta/zap/<tx>/stage.
func stageIncomingBytes(b *fsq.DeliveryRoot, tx, rootArtifact string, parked, incoming *zapstate.Manifest) error {
	parkedRoster := false
	for _, entry := range parked.Entries {
		if entryTarget(entry) == "meta/config.json" {
			parkedRoster = true
		}
	}
	stageByEntry := map[string]string{}
	for _, e := range incoming.Entries {
		// Identical records can occur at more than one portable path. Key by
		// entry identity, not blob digest: Read invokes the visitor once for
		// every entry sharing a blob, and each needs its own staged path.
		stageByEntry[e.Root+"\x00"+e.Path] = stageRel(tx, "stage", entryTarget(e))
	}
	f, err := os.Open(rootArtifact)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, _, err = zapstate.Read(f, func(e zapstate.Entry, blob []byte) error {
		stage, ok := stageByEntry[e.Root+"\x00"+e.Path]
		if !ok {
			return nil
		}
		if entryTarget(e) == "meta/config.json" && parkedRoster {
			local, err := readRecord(b, "meta/config.json")
			if err != nil {
				return err
			}
			blob, err = mergeRoster(local, blob)
			if err != nil {
				return err
			}
		}
		// The transfer family lock is held, so write the staged bytes directly
		// under the slot root. The delivery-root create path guards against
		// uncoordinated writers; this write is coordinated by the transfer lock.
		return writeStagedFile(filepath.Join(b.Base(), stage), blob)
	})
	return err
}

// writeStagedFile writes one staged file, creating parents and syncing the
// file. The caller holds the transfer family lock.
func writeStagedFile(path string, blob []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err := f.Write(blob); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// verifyHandoffs checks each non-waived sealed handoff is present in the
// incoming mail of its root and seat.
func verifyHandoffs(incoming *zapstate.Manifest) error {
	for _, h := range incoming.Handoffs {
		if h.Waived {
			continue
		}
		if h.ID == "" {
			return errors.New("PROTO_MISMATCH: a non-waived handoff carries an id")
		}
		if !handoffPresent(incoming, h) {
			return fmt.Errorf("UNSETTLED_STATE: sealed handoff %s/%s/%s is not in the incoming mail", h.Root, h.Seat, h.ID)
		}
	}
	return nil
}

// handoffPresent reports whether the sealed handoff id appears in the incoming
// entries for its root and seat.
func handoffPresent(incoming *zapstate.Manifest, h zapstate.Handoff) bool {
	for _, e := range incoming.Entries {
		if e.Root == h.Root && e.Origin != nil && e.Origin.Mailbox == h.Seat && e.Origin.ID == h.ID {
			return true
		}
	}
	return false
}

// checkTargetSafety refuses absolute or escaping targets and any target inside
// the reserved host-local transfer directory.
func checkTargetSafety(target string) error {
	clean := filepath.Clean(target)
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("UNSUPPORTED_LAYOUT: target %q escapes the slot", target)
	}
	slash := filepath.ToSlash(clean)
	if slash == "meta/zap" || strings.HasPrefix(slash, "meta/zap/") {
		return fmt.Errorf("UNSUPPORTED_LAYOUT: target %q is inside the reserved transfer directory", target)
	}
	return nil
}

// buildWorktreePlans stages each incoming worktree export and records its plan.
// The worktree builder is the only part that touches Git; it creates no branch.
// Worktree staging lands with the Z3 build increment; an offer with no worktree
// exports yields an empty, non-nil slice.
// buildWorktreePlans stages each incoming worktree export as a registered
// detached worktree in the destination repository and records its plan entry.
// Stage, Target and Displaced are absolute worktree paths that activation feeds
// to git worktree move; no branch is created here. Entries are sorted by id so
// the plan digest is deterministic.
func (p *realPreparer) buildWorktreePlans(ctx context.Context, id prepareIdentity, staging string, artifacts []zaptx.Artifact) ([]zaptx.PlanWorktree, error) {
	if len(artifacts) > 0 {
		return nil, errors.New("UNSUPPORTED_LAYOUT: worktree artifacts do not carry destination-bound repository and entry identities")
	}
	if len(artifacts) == 0 {
		return []zaptx.PlanWorktree{}, nil
	}
	repoRoot := p.slot.Workspace
	if repoRoot == "" {
		return nil, errors.New("UNSUPPORTED_LAYOUT: worktree transfer requires a workspace repository")
	}
	commonDir, err := workspace.ZapGitCommonDir(ctx, repoRoot)
	if err != nil {
		return nil, err
	}
	stageRoot := filepath.Join(commonDir, "amq-zap-stage-"+id.Tx)
	displacedRoot := filepath.Join(commonDir, "amq-zap-displaced-"+id.Tx)
	if err := os.MkdirAll(stageRoot, 0o700); err != nil {
		return nil, err
	}

	// Validate every incoming path before the first repository effect. The
	// manifest paths are relative to the source repository root.
	manifests := make([][]workspace.ZapPreparedWorktree, len(artifacts))
	for i, artifact := range artifacts {
		artifactPath := filepath.Join(staging, "artifact-"+artifact.Name)
		entries, err := workspace.ZapReadWorktreeArtifact(artifactPath)
		if err != nil {
			return nil, err
		}
		manifests[i] = make([]workspace.ZapPreparedWorktree, len(entries))
		for j, entry := range entries {
			target := filepath.Join(repoRoot, filepath.FromSlash(entry.Path))
			stage := filepath.Join(stageRoot, entry.ID)
			displaced := filepath.Join(displacedRoot, entry.ID)
			if err := workspace.ZapCheckPrepareTarget(repoRoot, target, p.slot.Root, p.slot.Control); err != nil {
				return nil, err
			}
			if workspace.ZapWorktreePathsOverlap(stage, target) || workspace.ZapWorktreePathsOverlap(displaced, target) {
				return nil, errors.New("UNSUPPORTED_LAYOUT: worktree staging or displacement overlaps its target")
			}
			manifests[i][j] = workspace.ZapPreparedWorktree{Entry: entry, StagePath: stage}
		}
	}
	for i := range manifests {
		for j := range manifests[i] {
			a := manifests[i][j]
			target := filepath.Join(repoRoot, filepath.FromSlash(a.Entry.Path))
			for k := range manifests {
				for l := range manifests[k] {
					b := manifests[k][l]
					other := filepath.Join(repoRoot, filepath.FromSlash(b.Entry.Path))
					if (i != k || j != l) && workspace.ZapWorktreePathsOverlap(target, other) {
						return nil, errors.New("UNSUPPORTED_LAYOUT: worktree targets overlap")
					}
					if workspace.ZapWorktreePathsOverlap(a.StagePath, other) {
						return nil, errors.New("UNSUPPORTED_LAYOUT: worktree staging overlaps a target")
					}
					displaced := filepath.Join(displacedRoot, b.Entry.ID)
					if workspace.ZapWorktreePathsOverlap(displaced, other) {
						return nil, errors.New("UNSUPPORTED_LAYOUT: worktree displacement overlaps a target")
					}
				}
			}
		}
	}

	plans := []zaptx.PlanWorktree{}
	for _, artifact := range artifacts {
		artifactPath := filepath.Join(staging, "artifact-"+artifact.Name)
		prepared, err := workspace.ZapPrepareWorktrees(ctx, repoRoot, artifactPath, stageRoot)
		if err != nil {
			return nil, err
		}
		for _, pw := range prepared {
			entry := pw.Entry
			contentDigest, err := workspace.DigestWorktreeFiles(entry)
			if err != nil {
				return nil, err
			}
			finalCommon, err := workspace.ZapGitCommonDir(ctx, pw.StagePath)
			if err != nil {
				return nil, err
			}
			target := filepath.Join(repoRoot, filepath.FromSlash(entry.Path))
			displaced := filepath.Join(displacedRoot, entry.ID)
			if err := workspace.ZapRequireSameDevice(pw.StagePath, target); err != nil {
				return nil, err
			}
			w := zaptx.PlanWorktree{
				Stage:              pw.StagePath,
				Target:             target,
				Head:               entry.HeadOID,
				Branch:             entry.Branch,
				BranchOld:          "absent",
				FinalCommonDir:     finalCommon,
				FinalAdminDir:      workspace.ZapWorktreeAdminDir(pw.StagePath),
				PriorContentDigest: "absent",
				PriorIndexDigest:   "absent",
				FinalContentDigest: contentDigest,
				FinalIndexDigest:   entry.IndexTree,
			}
			priorContent, priorIndex, err := workspace.ZapInspectWorktree(ctx, target)
			if err != nil {
				return nil, err
			}
			if priorContent != "absent" {
				if priorIndex == "" {
					return nil, errors.New("UNSUPPORTED_LAYOUT: parked worktree has an unreadable index")
				}
				w.PriorContentDigest = priorContent
				w.PriorIndexDigest = priorIndex
				w.Displaced = displaced
				w.CommonDir, err = workspace.ZapGitCommonDir(ctx, target)
				if err != nil {
					return nil, err
				}
				w.AdminDir = workspace.ZapWorktreeAdminDir(target)
				w.BranchOld, err = workspace.ZapWorktreeBranchOld(ctx, target, entry.Branch)
				if err != nil {
					return nil, err
				}
			}
			plans = append(plans, w)
		}
	}
	if err := workspace.ZapSyncTree(stageRoot); err != nil {
		return nil, err
	}
	sort.Slice(plans, func(i, j int) bool { return plans[i].Target < plans[j].Target })
	return plans, nil
}

// writePlan validates, canonicalizes and writes the plan to
// <control>/plans/<tx>.json, returning the sha256 of the canonical bytes.
func writePlan(c *fsq.DeliveryRoot, tx string, plan *zaptx.Plan) (string, error) {
	data, err := zaptx.MarshalPlan(*plan)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	// CreateExclusiveStream creates the plans parent directory itself.
	name := filepath.Join("plans", tx+".json")
	if err := c.CreateExclusiveStream(name, 0600, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	}); err != nil {
		return "", err
	}
	if err := c.SyncRegularNoFollow(name); err != nil {
		return "", err
	}
	if err := c.SyncDirChain("plans"); err != nil {
		return "", err
	}
	return digest, nil
}
