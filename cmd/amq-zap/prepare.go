package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapworktree"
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
	var planDigest string
	err := zapgate.WithTransferFamily(p.slot.Root, func(b, c *fsq.DeliveryRoot, m zapgate.Marker, g zapgate.Gate) error {
		begin, seal, err := zaptx.PrepareLineageLocked(c, g, id.Tx)
		if err != nil {
			return err
		}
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
		if err := verifyRosterLineage(b, rootArtifact, parked, incoming); err != nil {
			return err
		}
		if incoming.Incarnation != begin.SrcSlot || m.Incarnation != begin.DstSlot {
			return errors.New("DESTINATION_LINEAGE_MISMATCH: manifest and durable begin name different slot incarnations")
		}
		if seal == nil {
			if len(parked.Entries) != 0 {
				return errors.New("DESTINATION_NOT_EMPTY: fresh destination has portable entries")
			}
		} else {
			sealed, err := verifySealedArtifacts(c, seal)
			if err != nil {
				return err
			}
			if err := verifyParkedRootSeal(parked, sealed); err != nil {
				return err
			}
		}

		// Refuse unsettled parked state before staging anything: a non-empty
		// parked inbox/tmp or receipts-pending means the seal did not capture a
		// clean portable tree.
		if err := refuseUnsettledParked(b); err != nil {
			return err
		}
		if seal != nil {
			if err := verifyReturnedWorktreeSet(p.slot.Workspace, seal.Artifacts, artifacts[1:]); err != nil {
				return err
			}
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
		if err := requireSameDevice(filepath.Join(b.Base(), "meta", "zap", id.Tx), b.Base(), "stage", "target"); err != nil {
			return err
		}
		// Each non-waived sealed handoff must be present in that root and
		// seat's incoming mail.
		if err := verifyHandoffs(incoming); err != nil {
			return err
		}

		// Worktrees are staged and recorded by the worktree plan builder.
		worktrees, err := p.buildWorktreePlans(ctx, id, staging, artifacts[1:], seal)
		if err != nil {
			return err
		}
		plan.Worktrees = worktrees
		if err := preparePlanParents(p.slot.Root, plan); err != nil {
			return err
		}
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
	m, _, err := zapstate.Read(f, nil, archiveClassify)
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
	if err := stageIncomingBytes(b, id.Tx, rootArtifact, &changed); err != nil {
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

	for _, family := range incoming.Roots {
		_, session, _ := strings.Cut(family.Key, "/")
		for _, agent := range family.Mailboxes {
			plan.Mailboxes = append(plan.Mailboxes, zaptx.PlanMailbox{Agent: agent, Session: session})
		}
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
		sameContent := hasParked && hasIncoming && parkedEntry.SHA256 == incomingEntry.SHA256
		if hasIncoming {
			stage = stageRel(id.Tx, "stage", target)
			digestPath := stage
			if sameContent {
				digestPath = target
			}
			d, err := zaptx.DigestPlanPath(b, digestPath)
			if err != nil {
				return nil, err
			}
			final = d
		}

		// Keep compares raw record content (the manifest SHA-256), because the
		// plan digest is path-qualified and so differs between the target and
		// the staged copy of identical bytes. A keep records the target-path
		// digest on both sides; activation checks the target against it.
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
func stageIncomingBytes(b *fsq.DeliveryRoot, tx, rootArtifact string, incoming *zapstate.Manifest) error {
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
		// The transfer family lock is held, so write the staged bytes directly
		// under the slot root. The delivery-root create path guards against
		// uncoordinated writers; this write is coordinated by the transfer lock.
		return writeStagedFile(b.Base(), stage, blob)
	}, archiveClassify)
	return err
}

// writeStagedFile writes one staged file, creating parents and syncing the
// file. The caller holds the transfer family lock.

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
		if e.Root == h.Root && e.Origin != nil && e.Origin.Mailbox == h.Seat && e.Origin.ID == h.ID && (e.Origin.Leaf == "inbox/new" || e.Origin.Leaf == "inbox/cur") {
			return true
		}
	}
	return false
}

// checkTargetSafety refuses absolute or escaping targets and any target inside
// the reserved host-local transfer directory.
func checkTargetSafety(target string) error {
	if !zapstate.Safe(target) || filepath.IsAbs(target) {
		return fmt.Errorf("UNSUPPORTED_LAYOUT: target %q is not a portable relative path", target)
	}
	clean := filepath.Clean(target)
	slash := filepath.ToSlash(clean)
	if slash == "meta/zap" || strings.HasPrefix(slash, "meta/zap/") {
		return fmt.Errorf("UNSUPPORTED_LAYOUT: target %q is inside the reserved transfer directory", target)
	}
	return nil
}

// buildWorktreePlans stages each incoming worktree export as a registered
// detached worktree in the destination repository and records its plan entry.
// Stage, Target and Displaced are absolute worktree paths that activation feeds
// to git worktree move; no branch is created here. Entries are sorted by id so
// the plan digest is deterministic.
func (p *realPreparer) readPriorWorktrees(seal *zaptx.SourceSeal) (map[string]zapworktree.ZapWorktreeEntry, error) {
	result := map[string]zapworktree.ZapWorktreeEntry{}
	if seal == nil {
		return result, nil
	}
	for _, artifact := range seal.Artifacts[1:] {
		entries, err := zapworktree.ZapReadWorktreeArtifact(filepath.Join(p.slot.Control, "seal-"+seal.Tx, artifact.Name))
		if err != nil {
			return nil, fmt.Errorf("PARKED_DIVERGED: retained worktree artifact %s is unreadable: %v", artifact.Name, err)
		}
		byID := make(map[string]zapworktree.ZapWorktreeEntry, len(entries))
		for _, entry := range entries {
			if byID[entry.ID].ID != "" {
				return nil, fmt.Errorf("PARKED_DIVERGED: duplicate retained worktree identity %s", entry.ID)
			}
			byID[entry.ID] = entry
		}
		if len(byID) != len(artifact.Worktrees) {
			return nil, fmt.Errorf("PARKED_DIVERGED: retained descriptor and worktree manifest differ")
		}
		for _, binding := range artifact.Worktrees {
			entry, ok := byID[binding.EntryID]
			if !ok {
				return nil, fmt.Errorf("PARKED_DIVERGED: retained worktree %s is absent", binding.EntryID)
			}
			result[artifact.RepoID+"\x00"+binding.Path] = entry
		}
	}
	return result, nil
}

func (p *realPreparer) buildWorktreePlans(ctx context.Context, id prepareIdentity, staging string, artifacts []zaptx.Artifact, priorSeal *zaptx.SourceSeal) ([]zaptx.PlanWorktree, error) {
	if p.slot.Workspace == "" {
		if len(artifacts) == 0 {
			return []zaptx.PlanWorktree{}, nil
		}
		return nil, errors.New("UNSUPPORTED_LAYOUT: worktree transfer requires a workspace repository")
	}
	scope, err := loadPlanScopeMode(ctx, p.slot.Workspace, p.slot.Env, p.slot.Root, false)
	if len(artifacts) == 0 && err != nil && errors.Is(err, fs.ErrNotExist) {
		return []zaptx.PlanWorktree{}, nil
	}
	if err != nil {
		return nil, err
	}
	bound, err := bindWorktreeDestinations(p.slot.Workspace, scope, artifacts)
	if err != nil {
		return nil, err
	}
	for _, repo := range scope.Repositories {
		if _, _, err := resolveRepositoryAnchor(ctx, p.slot.Workspace, repo); err != nil {
			return nil, err
		}
	}
	if len(artifacts) == 0 {
		return []zaptx.PlanWorktree{}, nil
	}
	prior, err := p.readPriorWorktrees(priorSeal)
	if err != nil {
		return nil, err
	}
	type target struct {
		repoID    string
		entry     zapworktree.ZapWorktreeEntry
		artifact  string
		repoRoot  string
		stageRoot string
		target    string
		stage     string
		displaced string
		parked    zapworktree.ZapWorktreeIdentity
	}
	targets := make([]target, 0)
	for i := range bound {
		artifact := &bound[i]
		checkout, commonDir, err := resolveRepositoryAnchor(ctx, p.slot.Workspace, byRepoID(scope, artifact.Artifact.RepoID))
		if err != nil {
			return nil, err
		}
		artifact.RepoRoot, artifact.CommonDir = checkout, commonDir
		stageRoot := filepath.Join(commonDir, "amq-zap-stage-"+id.Tx)
		displacedRoot := filepath.Join(commonDir, "amq-zap-displaced-"+id.Tx)
		artifactPath := filepath.Join(staging, "artifact-"+artifact.Artifact.Name)
		entries, err := zapworktree.ZapReadWorktreeArtifact(artifactPath)
		if err != nil {
			return nil, err
		}
		byID := make(map[string]zapworktree.ZapWorktreeEntry, len(entries))
		for _, entry := range entries {
			if byID[entry.ID].ID != "" {
				return nil, errors.New("UNSUPPORTED_LAYOUT: duplicate worktree entry identity")
			}
			byID[entry.ID] = entry
		}
		if len(byID) != len(artifact.Entries) {
			return nil, errors.New("UNSUPPORTED_LAYOUT: worktree manifest does not bijectively match its descriptor")
		}
		for _, binding := range artifact.Entries {
			entry, ok := byID[binding.EntryID]
			if !ok {
				return nil, errors.New("UNSUPPORTED_LAYOUT: descriptor names an absent worktree entry")
			}
			delete(byID, binding.EntryID)
			targets = append(targets, target{repoID: artifact.Artifact.RepoID, entry: entry, artifact: artifactPath, repoRoot: artifact.RepoRoot, stageRoot: stageRoot, target: binding.Target, stage: filepath.Join(stageRoot, entry.ID), displaced: filepath.Join(displacedRoot, entry.ID)})
		}
		if len(byID) != 0 {
			return nil, errors.New("UNSUPPORTED_LAYOUT: worktree manifest has entries absent from its descriptor")
		}
	}
	for i := range targets {
		a := &targets[i]
		parkedContent, _, err := zapworktree.ZapInspectWorktreeAgainst(ctx, a.target, prior[a.repoID+"\x00"+pathRelative(p.slot.Workspace, a.target)].IndexTree, a.entry.IndexTree)
		if err != nil {
			return nil, err
		}
		if priorSeal == nil && parkedContent != "absent" {
			return nil, errors.New("DESTINATION_NOT_EMPTY: fresh preparation found a parked worktree")
		}
		if priorSeal != nil {
			sealed, ok := prior[a.repoID+"\x00"+pathRelative(p.slot.Workspace, a.target)]
			if !ok {
				return nil, fmt.Errorf("PARKED_DIVERGED: retained worktree %s/%s is absent from the previous seal", a.repoID, a.entry.ID)
			}
			sealedContent, err := zapworktree.DigestWorktreeFiles(sealed)
			if err != nil {
				return nil, fmt.Errorf("PARKED_DIVERGED: parked worktree %s has unreadable sealed evidence", a.target)
			}
			identity, err := zapworktree.VerifyZapWorktreeIdentity(ctx, zapworktree.ZapWorktreeIdentity{Path: a.target, Head: sealed.HeadOID, Branch: sealed.Branch, ContentDigest: sealedContent, IndexTree: sealed.IndexTree})
			if err != nil {
				return nil, fmt.Errorf("PARKED_DIVERGED: parked worktree %s differs from the previous seal: %v", a.target, err)
			}
			a.parked = identity
		}
		if err := zapworktree.ZapCheckPrepareTarget(a.repoRoot, a.target, p.slot.Root, p.slot.Control); err != nil {
			return nil, err
		}
		for j := range targets {
			b := targets[j]
			if i != j && zapworktree.ZapPortablePathsCollide(a.target, b.target) {
				return nil, errors.New("UNSUPPORTED_LAYOUT: worktree targets overlap")
			}
			if zapworktree.ZapPortablePathsCollide(a.stage, b.target) || zapworktree.ZapPortablePathsCollide(a.displaced, b.target) {
				return nil, errors.New("UNSUPPORTED_LAYOUT: worktree staging or displacement overlaps a target")
			}
		}
	}
	for i := range bound {
		artifact := &bound[i]
		checkout, commonDir, err := resolveRepositoryAnchor(ctx, p.slot.Workspace, byRepoID(scope, artifact.Artifact.RepoID))
		if err != nil {
			return nil, err
		}
		artifact.RepoRoot, artifact.CommonDir = checkout, commonDir
		if priorSeal == nil {
			entries, readErr := zapworktree.ZapReadWorktreeArtifact(filepath.Join(staging, "artifact-"+artifact.Artifact.Name))
			if readErr != nil {
				return nil, readErr
			}
			if err := zapworktree.ZapPrepareBranchTargets(ctx, checkout, entries); err != nil {
				return nil, err
			}
		}
		stageRoot := filepath.Join(commonDir, "amq-zap-stage-"+id.Tx)
		if err := os.MkdirAll(stageRoot, 0o700); err != nil {
			return nil, err
		}
		if _, err := zapworktree.ZapPrepareWorktrees(ctx, artifact.RepoRoot, filepath.Join(staging, "artifact-"+artifact.Artifact.Name), stageRoot); err != nil {
			return nil, err
		}
	}
	plans := []zaptx.PlanWorktree{}
	for _, item := range targets {
		entry := item.entry
		contentDigest, err := zapworktree.DigestWorktreeFiles(entry)
		if err != nil {
			return nil, err
		}
		finalCommon, err := zapworktree.ZapGitCommonDir(ctx, item.stage)
		if err != nil {
			return nil, err
		}
		finalContent, finalIndex, err := zapworktree.ZapInspectWorktreeAgainst(ctx, item.stage, entry.IndexTree, entry.IndexTree)
		if err != nil {
			return nil, err
		}
		if finalContent != contentDigest || finalIndex != entry.IndexTree {
			return nil, errors.New("DIGEST_MISMATCH: staged worktree content or index differs from its descriptor")
		}
		head, err := zapworktree.ZapPrepareHead(ctx, item.stage)
		if err != nil || head != entry.HeadOID {
			return nil, errors.New("DIGEST_MISMATCH: staged worktree HEAD differs from its descriptor")
		}
		if err := zapworktree.ZapLinkedWorktreeIdentity(ctx, item.stage, finalCommon); err != nil {
			return nil, err
		}
		w := zaptx.PlanWorktree{Stage: item.stage, Target: item.target, Head: entry.HeadOID, Branch: entry.Branch, BranchOld: "absent", FinalCommonDir: finalCommon, FinalAdminDir: zapworktree.ZapWorktreeAdminDir(item.stage), PriorContentDigest: "absent", PriorIndexDigest: "absent", PriorHead: "absent", PriorBranch: "", FinalContentDigest: finalContent, FinalIndexDigest: finalIndex}
		if item.parked.Path != "" {
			w.PriorContentDigest, w.PriorIndexDigest, w.PriorHead, w.PriorBranch = item.parked.ContentDigest, item.parked.IndexTree, item.parked.Head, item.parked.Branch
			w.Displaced, w.CommonDir, w.AdminDir = item.displaced, item.parked.CommonDir, item.parked.AdminDir
			w.BranchOld, err = zapworktree.ZapWorktreeBranchOld(ctx, item.target, entry.Branch)
			if err != nil {
				return nil, err
			}
		}
		plans = append(plans, w)
	}
	for _, item := range targets {
		if err := zapworktree.ZapSyncTree(item.stageRoot); err != nil {
			return nil, err
		}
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
