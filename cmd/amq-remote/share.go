package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
	"github.com/avivsinai/agent-message-queue/internal/remote/manifest"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

// shareDefaultDays is the attestation window when --days is not given. The
// design bounds NIP-OA lifetime between 1 hour and 90 days; 30 days is the
// working default, renewed by `share --renew` before expiry (doctor warns
// 7 days ahead).
const shareDefaultDays = 30

// shareTagFile stores ONE owner-signed NIP-OA tag (one kind) next to the
// body key so serve can present it on NIP-42 AUTH. Shape:
//
//	{"kind":20003,"owner_pubkey":"...","conditions":"...","sig":"..."}
//
// The body secret never appears here or in argv; the owner signs the
// printed preimage with their own Buzz identity offline and hands the tag
// back through --tag-file.
type shareTagFile struct {
	Kind        uint16 `json:"kind"`
	OwnerPubKey string `json:"owner_pubkey"`
	Conditions  string `json:"conditions"`
	Sig         string `json:"sig"`
}

// shareKeyDir returns <root>/extensions/remote/keys/<session> — the
// remote-owned key location (the bridge reads the path via config flag,
// never writes it). The session id must be a single safe path component;
// traversal or escaping is refused, so body.key is never written outside
// --root.
func shareKeyDir(root, session string) (string, error) {
	if session == "" || session == "." || session == ".." ||
		strings.ContainsAny(session, "/\\") || strings.ContainsRune(session, 0) {
		return "", protocol.Refuse(protocol.CodeInvalid, "--session must be one path component, got %q", session)
	}
	dir := filepath.Join(root, stateDirName, "keys", filepath.Clean("/" + session)[1:])
	// Defense in depth: the resolved dir must stay inside the keys root.
	keysRoot := filepath.Join(root, stateDirName, "keys")
	resolved, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	rootResolved, err := filepath.Abs(keysRoot)
	if err != nil {
		return "", err
	}
	if resolved != rootResolved && !strings.HasPrefix(resolved, rootResolved+string(filepath.Separator)) {
		return "", protocol.Refuse(protocol.CodeInvalid, "--session %q escapes the key directory", session)
	}
	return dir, nil
}

// validateKeyDirSymlinks walks the FULL owned path from root down to dir
// (including extensions/remote/keys itself and its parents, because
// checking only below the keys root misses a symlink AT keys that redirects
// mint outside the root) and refuses any symlink or non-directory
// component. Absent components are fine — Mint creates real directories.
func validateKeyDirSymlinks(root, dir string) error {
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return err
	}
	cur := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return protocol.Refuse(protocol.CodeInvalid, "key path component %s is a symlink; refusing", cur)
		}
		if !fi.IsDir() {
			return protocol.Refuse(protocol.CodeInvalid, "key path component %s is not a directory", cur)
		}
	}
	return nil
}

func share(args []string, stdout, stderr io.Writer) (int, error) {
	fs := flag.NewFlagSet("share", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	root := fs.String("root", os.Getenv(sessionpin.EnvRoot), "AMQ root directory (default AM_ROOT)")
	session := fs.String("session", "", "shared session id (required)")
	renew := fs.Bool("renew", false, "re-print preimages for a fresh attestation window (all kinds)")
	days := fs.Int("days", 0, "attestation window in days (default 30; 1..90; on renew, an explicit --days that cannot exceed the current bounds is REFUSED, not silently bumped)")
	tagFile := fs.String("tag-file", "", "JSON file with one owner-signed tag {kind,owner_pubkey,conditions,sig}")
	bundle := fs.String("bundle", "", "JSON array of owner-signed tags, one file for every kind in the window")
	target := fs.String("target", "", "adapter target bound into the manifest relay block; requires --relay")
	relayURL := fs.String("relay", "", "relay wss:// URL written into the manifest relay block; requires --target")
	dmChannel := fs.String("dm-channel", "", "owner's Buzz DM channel id; with --native-session, turns on owner DM commands in the relay block")
	nativeSession := fs.String("native-session", "", "native session id approved for sharing (see amq-remote inspect); set with --dm-channel")
	minEvidence := fs.String("min-evidence", "", "submit evidence floor for this share: admitted (default) or submitted; requires --target and --relay")
	presence := fs.String("presence", "", "display name for the body's Buzz profile and status; turns on presence; requires --target and --relay")
	dryRun := fs.Bool("dry-run", false, "print preimages without writing or changing anything")
	var enable []uint16
	fs.Func("enable", "opt in to an extra share surface for a new window (repeatable): buzz-dm (kinds 9, 40003), buzz-profile (kind 0)", func(v string) error {
		kinds, ok := shareSurfaces[v]
		if !ok {
			return fmt.Errorf("unknown surface %q (want buzz-dm or buzz-profile)", v)
		}
		enable = append(enable, kinds...)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(stdout)
			fs.PrintDefaults()
			return 0, nil
		}
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "%v", err)
	}
	daysSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "days" {
			daysSet = true
		}
	})
	if *root == "" {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "--root or AM_ROOT is required")
	}
	if !filepath.IsAbs(*root) {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "--root must be absolute")
	}
	if daysSet && *days == 0 {
		// An EXPLICIT --days 0 is out of range, never silently promoted to
		// the default; only an unset flag gets the
		// documented default.
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "--days must be 1..90 (NIP-OA window bounds), got 0")
	}
	if *days == 0 {
		*days = shareDefaultDays // unset flag: the documented default
	}
	if *days < 1 || *days > 90 {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "--days must be 1..90 (NIP-OA window bounds), got %d", *days)
	}
	if *tagFile != "" && *bundle != "" {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "set only one of --tag-file or --bundle")
	}
	if (*target == "") != (*relayURL == "") {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "--target and --relay are set together")
	}
	if (*dmChannel == "") != (*nativeSession == "") {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "--dm-channel and --native-session are set together")
	}
	if *dmChannel != "" && *target == "" {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "--dm-channel needs --target and --relay")
	}
	switch {
	case *presence != "" && *target == "":
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "--presence needs --target and --relay")
	case *minEvidence != "" && *target == "":
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "--min-evidence needs --target and --relay")
	case *minEvidence != "" && *minEvidence != protocol.EvidenceAdmitted && *minEvidence != protocol.EvidenceSubmitted:
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "--min-evidence must be admitted or submitted, got %q", *minEvidence)
	}
	bind := relayBinding{target: *target, relayURL: *relayURL, dmChannel: *dmChannel, nativeSession: *nativeSession, minEvidence: *minEvidence, presence: *presence}

	keyDir, err := shareKeyDir(*root, *session)
	if err != nil {
		return protocol.ExitUsage, err
	}
	if err := validateKeyDirSymlinks(*root, keyDir); err != nil {
		return protocol.ExitActionRequired, err
	}

	// --dry-run NEVER mutates state: if a key exists report it, otherwise
	// report what mint WOULD do, without writing body.key.
	keyPath := filepath.Join(keyDir, "body.key")
	k, loadErr := bodykey.Load(keyPath)
	// ONE loader reads all five state leaves once. Confinement,
	// dry-run validation, mint/renew/enroll and doctor all branch on the
	// typed outcomes; nothing below re-reads the state files.
	st, err := loadShareState(keyDir)
	if err != nil {
		return protocol.ExitActionRequired, err
	}
	// State-leaf confinement runs BEFORE anything else — dry-run, mint,
	// renew — and refuses on every leaf, every command.
	if err := st.refuseIfConfined(); err != nil {
		return protocol.ExitActionRequired, err
	}
	if *dryRun {
		// Preview and apply run the SAME read-only validation: a dry-run must
		// never offer signing data that a real run would refuse, and the
		// validation runs BEFORE the missing-key early return — with no
		// body.key and a corrupt staged leaf the preview refuses, it does not
		// say "would mint".
		leaves := st.unreadableLeaves()
		if len(leaves) > 0 {
			l := leaves[0]
			if l.Path == filepath.Join(keyDir, stagedName) {
				return protocol.ExitActionRequired, stagedCorruptRefusal(*session, l)
			}
			return protocol.ExitActionRequired, l.Err
		}
		if *bundle == "" && *tagFile == "" && *target != "" {
			return previewRelayShare(*root, *session, bind, st, stdout)
		}
		if loadErr != nil && !errors.Is(loadErr, os.ErrNotExist) {
			// A body.key that is not a body key is refused by the real run
			// too: mint never overwrites an existing file.
			return protocol.ExitActionRequired, fmt.Errorf("body key at %s: %w", keyPath, loadErr)
		}
		if *bundle != "" || *tagFile != "" {
			// A missing key leaves k nil: the key a real run mints matches
			// no owner tag.
			return previewEnrollment(*root, *session, bind, keyDir, *bundle, *tagFile, k, st, stdout)
		}
		if loadErr != nil {
			say(stdout, "dry-run: no body key at %s — a real run would mint one", keyPath)
			return 0, nil
		}
		// Owners sign ONLY preimages printed from a PERSISTED pending window.
		// A renewal
		// preview ALWAYS validates and calculates the REQUESTED renewal —
		// including the explicit --days bounds — whether or not a window
		// exists; it is labelled non-enrollable and the current window is
		// never substituted for it (with --renew --days 1 over a --days 90
		// window the preview refuses exactly where the real run refuses).
		// The dry run asks the same questions as the real run, through the
		// same functions, and stops before the first write.
		preview, err := renewalWindow(st, *days, daysSet, enable)
		if err != nil {
			return protocol.ExitActionRequired, err
		}
		st2, err := st.afterReconcile(*session)
		if err != nil {
			return protocol.ExitActionRequired, err
		}
		outcome, code, err := shareDisposition(*session, st2, *renew, enable)
		if err != nil {
			return code, err
		}
		switch outcome {
		case shareReprintOutstanding:
			printShareOutstanding(stdout, *session, k, outstandingPending(st2.Pending.Tags, st2.Staged.Tags, st2.Enrolled.Gen), st2.Staged.Tags, st2.Pending.Tags, st2.Enrolled.Gen)
		case shareShowEnrolled:
			printShareEnrolled(stdout, *session, k, st2.Enrolled.Gen.Tags)
		default:
			if *renew {
				printSharePending(stdout, *session, k, preview.tags, preview.notAfter)
				say(stdout, "(dry-run preview only: no state written; bound is fixed when --renew runs — sign the preimages that plain share prints afterwards)")
			} else {
				printShareDryRun(stdout, *session, k, *days, enable)
			}
		}
		return 0, nil
	}

	// The real run validates the loaded snapshot BEFORE minting
	// or reconciling anything — mint must not create body.key/body.pub
	// next to state it is about to refuse (with no body.key and a corrupt
	// staged leaf the run exits 6 WITHOUT minting).
	leaves := st.unreadableLeaves()
	if len(leaves) > 0 {
		l := leaves[0]
		if l.Path == filepath.Join(keyDir, stagedName) {
			return protocol.ExitActionRequired, stagedCorruptRefusal(*session, l)
		}
		return protocol.ExitActionRequired, l.Err
	}

	// Binding an already enrolled session writes the manifest and does not
	// mint a key. A missing enrollment refuses before any file is created.
	if *bundle == "" && *tagFile == "" && *target != "" {
		return writeRelayShare(*root, *session, bind, keyDir)
	}

	// Load-or-mint the body keypair. Mint is refused if a key already
	// exists; renewal and tag enrollment reuse the existing key.
	if loadErr != nil {
		if !errors.Is(loadErr, os.ErrNotExist) && !errors.Is(loadErr, bodykey.ErrWrongFormat) {
			return protocol.ExitActionRequired, fmt.Errorf("body key at %s: %w", keyPath, loadErr)
		}
		if k, err = bodykey.Mint(keyDir); err != nil {
			// Name the offending leaf, not body.key: Mint can refuse over
			// body.pub too (body.pub is checked first).
			return protocol.ExitActionRequired, fmt.Errorf("mint body keypair in %s: %w", keyDir, err)
		}
	}

	if *bundle != "" {
		tags, pending, code, err := loadBundle(*session, keyDir, *bundle, k, st, false)
		if code != 0 || err != nil {
			return code, err
		}
		if *target != "" {
			return bindBundle(*root, *session, bind, keyDir, tags, pending)
		}
		if err := publishBundle(*session, keyDir, tags, pending); err != nil {
			return protocol.ExitActionRequired, err
		}
		return 0, nil
	}
	if *tagFile != "" {
		return enrollTag(*session, keyDir, *tagFile, k, st, false)
	}

	return mintOrRenewShare(*root, *session, keyDir, k, st, *days, daysSet, *renew, enable, stdout, stderr)
}

// previewEnrollment is the --dry-run of --bundle and --tag-file: the same
// validation as the real run, with no write.
func previewEnrollment(root, session string, bind relayBinding, keyDir, bundle, tagFile string, k *bodykey.BodyKey, st *shareState, stdout io.Writer) (int, error) {
	if bundle == "" {
		if code, err := enrollTag(session, keyDir, tagFile, k, st, true); code != 0 || err != nil {
			return code, err
		}
		say(stdout, "dry-run: the tag in %s would be enrolled", tagFile)
		return 0, nil
	}
	tags, pending, code, err := loadBundle(session, keyDir, bundle, k, st, true)
	if code != 0 || err != nil {
		return code, err
	}
	if bind.target != "" {
		if err := bind.requireGrants(session, tags); err != nil {
			return protocol.ExitActionRequired, err
		}
		if !lock.AdvisoryLockAvailable() {
			return protocol.ExitActionRequired, errNoManifestLock
		}
		if _, code, err := prepareManifest(manifest.DefaultPath(filepath.Join(root, stateDirName)), session, bind, tags[0].OwnerPubKey); err != nil {
			return code, err
		}
	}
	st2, err := st.afterReconcile(session)
	if err != nil {
		return protocol.ExitActionRequired, err
	}
	if _, err := checkBundleCoverage(st2, tags, pending); err != nil {
		return protocol.ExitActionRequired, err
	}
	say(stdout, "dry-run: the bundle in %s would be enrolled", bundle)
	return 0, nil
}

// mintOrRenewShare persists one pending window per kind and prints its
// preimages for the owner to sign, or, without --renew, reprints an
// incomplete enrollment or the enrolled state.
func mintOrRenewShare(root, session, keyDir string, k *bodykey.BodyKey, st *shareState, days int, daysSet, renew bool, enable []uint16, stdout, stderr io.Writer) (int, error) {
	// Mint or renew: persist one pending window per kind so doctor can warn
	// before expiry, and print the preimages for the owner to sign. The
	// window arithmetic lives in ONE place (renewalWindow) so --dry-run
	// previews exactly what a real run mints.
	window, err := renewalWindow(st, days, daysSet, enable)
	if err != nil {
		return protocol.ExitActionRequired, err
	}
	notAfter, pending := window.notAfter, window.tags
	if rerr := reconcileStagedState(session, keyDir, st); rerr != nil {
		return protocol.ExitActionRequired, rerr
	}
	// Re-load after reconciliation: stale leftovers may be gone. The loader
	// is the only reader, so a fresh snapshot is a fresh call.
	st2, err := loadShareState(keyDir)
	if err != nil {
		return protocol.ExitActionRequired, err
	}
	if err := st2.refuseIfConfined(); err != nil {
		return protocol.ExitActionRequired, err
	}
	outcome, code, err := shareDisposition(session, st2, renew, enable)
	if err != nil {
		return code, err
	}
	switch outcome {
	case shareReprintOutstanding:
		// An enrollment is incomplete: reprint the OUTSTANDING pending
		// preimages (the owner signs one kind at a time offline and must be
		// able to recover the preimage list without rotating the window).
		// Enrolled credentials are untouched.
		pendingTags := st2.Pending.Tags
		outstanding := outstandingPending(pendingTags, st2.Staged.Tags, st2.Enrolled.Gen)
		printShareOutstanding(stdout, session, k, outstanding, st2.Staged.Tags, pendingTags, st2.Enrolled.Gen)
		return 0, nil
	case shareShowEnrolled:
		// Fully enrolled; plain `share` does not disturb the state. Print the
		// ENROLLED state (expiry derived from the signed conditions).
		printShareEnrolled(stdout, session, k, st2.Enrolled.Gen.Tags)
		return 0, nil
	}
	if err := writeSharePending(keyDir, pending, notAfter); err != nil {
		return protocol.ExitActionRequired, err
	}
	printSharePending(stdout, session, k, pending, notAfter)
	say(stderr, "save this output, sign it in one step, then enroll the bundle:\n  amq-owner-sign --share <this-output> --out <bundle.json> --relay <wss-url>\n  amq-remote share --root %s --session %s --bundle <bundle.json> --target <target> --relay <wss-url> [--dm-channel <channel> --native-session <id>]", root, session)
	return 0, nil
}

type shareOutcome int

const (
	// shareWriteWindow mints or renews a pending window.
	shareWriteWindow shareOutcome = iota
	shareReprintOutstanding
	shareShowEnrolled
)

// shareDisposition decides what a real `share` run does with the loaded
// state after the window is computed, and returns the refusal exit code with
// any error. --dry-run calls it too, so a preview cannot drift from the run.
func shareDisposition(session string, st *shareState, renew bool, enable []uint16) (shareOutcome, int, error) {
	if renew {
		return shareWriteWindow, 0, nil
	}
	enrolled := st.Enrolled.Gen != nil && len(st.Enrolled.Gen.Tags) > 0
	if st.Pending.State != leafAbsent && len(st.Pending.Tags) > 0 {
		if st.Staged.Err != nil {
			return 0, protocol.ExitActionRequired, stagedCorruptRefusal(session, st.Staged.leafRead)
		}
		return shareReprintOutstanding, 0, nil
	}
	if enrolled && len(enable) > 0 {
		// A new surface needs fresh owner signatures in a new window; the
		// enrolled grants stay active until it completes.
		return 0, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid,
			"--enable on an enrolled session needs --renew: the new window keeps every enrolled kind and adds the surface")
	}
	if enrolled {
		return shareShowEnrolled, 0, nil
	}
	return shareWriteWindow, 0, nil
}

// shareWindow is one computed attestation window: the per-kind condition
// strings plus the window's not-after bound. Computed by renewalWindow for
// BOTH real runs and --dry-run previews so the preview cannot drift from
// what a real run mints.
type shareWindow struct {
	notAfter time.Time
	tags     []shareTagFile
}

// renewalWindow computes the attestation window a real `share`/`share
// --renew` run would persist. It consumes the loader snapshot: no
// re-reads, and the confinement check already ran in the caller.
func renewalWindow(st *shareState, days int, daysExplicit bool, enable []uint16) (shareWindow, error) {
	notAfter := time.Now().Add(time.Duration(days) * 24 * time.Hour)
	// Unreadable state is NOT absence: a renewal over torn state would mint a
	// window no tag can ever be enrolled into.
	// Fail closed like every other path.
	if st.Pending.Err != nil {
		return shareWindow{}, st.Pending.Err
	}
	if st.Enrolled.Err != nil {
		return shareWindow{}, st.Enrolled.Err
	}
	var maxPending int64
	if len(st.Pending.Tags) > 0 {
		maxPending = maxPendingBound(st.Pending.Tags)
	}
	var maxEnrolled int64
	if st.Enrolled.Gen != nil {
		maxEnrolled = maxPendingBound(st.Enrolled.Gen.Tags)
	}
	// An EXPLICIT --days is never silently overridden by the bump. If the
	// requested window would not clear the
	// bounds the renewal must exceed, REFUSE with the minimum that would
	// work — shortening the horizon has no silent path. The default (no
	// --days) keeps the bump so plain renewals never fail.
	minDays := max(maxPending, maxEnrolled)
	if minDays > 0 && notAfter.Unix() <= minDays {
		if daysExplicit {
			need := int(time.Until(time.Unix(minDays, 0)).Hours()/24) + 1
			if need < 1 {
				need = 1
			}
			if need > 90 {
				need = 90 // never exceed the NIP-OA bound in the message
			}
			return shareWindow{}, protocol.Refuse(protocol.CodeInvalid,
				"--days %d would not exceed the current window bounds; a renewal must set a later bound. Minimum --days that works: %d", days, need)
		}
		notAfter = time.Unix(minDays+1, 0)
	}
	kinds := windowKinds(st, enable)
	tags := make([]shareTagFile, 0, len(kinds))
	for _, kind := range kinds {
		tags = append(tags, shareTagFile{Kind: kind, Conditions: bodykey.ShareConditions(kind, notAfter.Unix())})
	}
	return shareWindow{notAfter: notAfter, tags: tags}, nil
}

// shareSurfaces maps an --enable surface to the extra kinds it needs owner
// grants for (the DM edge publishes kind 9 rows and kind 40003 edits; the
// owned-agent profile is kind 0).
var shareSurfaces = map[string][]uint16{
	"buzz-dm":      {9, 40003},
	"buzz-profile": {0},
}

// windowKinds is the kind set a new window requests: the base ShareKinds,
// every kind already enrolled or pending (a renewal never drops a grant),
// and any newly enabled surface. Base kinds come first in their fixed
// order, extras ascending, so preimage output is stable.
func windowKinds(st *shareState, enable []uint16) []uint16 {
	set := map[uint16]bool{}
	for _, k := range bodykey.ShareKinds {
		set[k] = true
	}
	if st.Enrolled.Gen != nil {
		for _, t := range st.Enrolled.Gen.Tags {
			set[t.Kind] = true
		}
	}
	for _, t := range st.Pending.Tags {
		set[t.Kind] = true
	}
	for _, k := range enable {
		set[k] = true
	}
	return orderedKinds(set)
}

// orderedKinds returns the keys of set: ShareKinds first in their order,
// then any others ascending.
func orderedKinds[V any](set map[uint16]V) []uint16 {
	out := make([]uint16, 0, len(set))
	base := map[uint16]bool{}
	for _, k := range bodykey.ShareKinds {
		base[k] = true
		if _, ok := set[k]; ok {
			out = append(out, k)
		}
	}
	extra := make([]uint16, 0)
	for k := range set {
		if !base[k] {
			extra = append(extra, k)
		}
	}
	sort.Slice(extra, func(i, j int) bool { return extra[i] < extra[j] })
	return append(out, extra...)
}

// leafConfinementReason classifies a non-regular lstat result.
func leafConfinementReason(fi os.FileInfo) string {
	if fi.Mode()&os.ModeSymlink != 0 {
		return "symlinked"
	}
	return "not a regular file"
}

// stateLeafError is the typed leaf-confinement refusal: it names the state
// file and why it was refused.
type stateLeafError struct {
	Path   string
	Reason string
}

func (e *stateLeafError) Error() string {
	return "state file " + e.Path + ": " + e.Reason + "; refusing"
}

// enrollTag validates one owner-signed tag against this session's body key
// and the pending window for its kind, then persists it. An invalid tag
// leaves any existing good enrollment untouched: validation runs on the real
// enrollment path and is never skipped.
func enrollTag(session, keyDir, tagPath string, k *bodykey.BodyKey, st *shareState, dry bool) (int, error) {
	// State-leaf confinement already ran in share() via refuseIfConfined.
	raw, err := os.ReadFile(tagPath)
	if err != nil {
		return protocol.ExitUsage, fmt.Errorf("--tag-file: %w", err)
	}
	var tf shareTagFile
	if err := json.Unmarshal(raw, &tf); err != nil {
		return protocol.ExitUsage, fmt.Errorf("--tag-file: %w", err)
	}
	pending, code, err := enrollablePending(session, keyDir, st, dry)
	if code != 0 || err != nil {
		return code, err
	}
	if code, err = matchShareTag(&tf, pending, k); code != 0 || err != nil {
		return code, err
	}
	if dry {
		return 0, nil
	}
	if err := writeShareTag(session, keyDir, &tf); err != nil {
		return protocol.ExitActionRequired, err
	}
	return 0, nil
}

// loadBundle reads and validates one owner-signed tag file. It does not
// write. An incomplete set or any rejected tag is refused here.
func loadBundle(session, keyDir, bundlePath string, k *bodykey.BodyKey, st *shareState, dry bool) ([]shareTagFile, []shareTagFile, int, error) {
	raw, err := os.ReadFile(bundlePath)
	if err != nil {
		return nil, nil, protocol.ExitUsage, fmt.Errorf("--bundle: %w", err)
	}
	var tags []shareTagFile
	if err := json.Unmarshal(raw, &tags); err != nil {
		return nil, nil, protocol.ExitUsage, fmt.Errorf("--bundle: %w", err)
	}
	if len(tags) == 0 {
		return nil, nil, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "--bundle is empty")
	}
	pending, code, err := enrollablePending(session, keyDir, st, dry)
	if code != 0 || err != nil {
		return nil, nil, code, err
	}
	seen := map[uint16]bool{}
	owner := ""
	for i := range tags {
		if seen[tags[i].Kind] {
			return nil, nil, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "--bundle repeats kind %d", tags[i].Kind)
		}
		seen[tags[i].Kind] = true
		if owner == "" {
			owner = tags[i].OwnerPubKey
		} else if tags[i].OwnerPubKey != owner {
			return nil, nil, protocol.ExitActionRequired, fmt.Errorf("--bundle tags name more than one owner")
		}
		if code, err = matchShareTag(&tags[i], pending, k); code != 0 || err != nil {
			return nil, nil, code, err
		}
	}
	return tags, pending, 0, nil
}

// bindBundle checks the manifest association under the lock, and only then
// publishes the bundle and the relay block. A refusal leaves the enrolled
// generation untouched.
func bindBundle(root, session string, bind relayBinding, keyDir string, tags, pending []shareTagFile) (int, error) {
	if err := bind.requireGrants(session, tags); err != nil {
		return protocol.ExitActionRequired, err
	}
	if !lock.AdvisoryLockAvailable() {
		return protocol.ExitActionRequired, errNoManifestLock
	}
	path := manifest.DefaultPath(filepath.Join(root, stateDirName))
	var code int
	err := lock.WithExclusiveFileLock(path+".lock", func() error {
		prepared, c, err := prepareManifest(path, session, bind, tags[0].OwnerPubKey)
		if err != nil {
			code = c
			return err
		}
		if err := publishBundle(session, keyDir, tags, pending); err != nil {
			code = protocol.ExitActionRequired
			return err
		}
		if err := manifest.Write(path, prepared); err != nil {
			code = protocol.ExitActionRequired
			return err
		}
		return nil
	})
	if err != nil && code == 0 {
		return protocol.ExitActionRequired, err
	}
	return code, err
}

// checkBundleCoverage refuses a bundle that misses a pending, base, or
// already enrolled kind, and returns the bundle indexed by kind.
func checkBundleCoverage(st *shareState, tags, pending []shareTagFile) (map[uint16]shareTagFile, error) {
	required := map[uint16]bool{}
	for _, kind := range bodykey.ShareKinds {
		required[kind] = true
	}
	if st.Enrolled.Gen != nil {
		for _, t := range st.Enrolled.Gen.Tags {
			required[t.Kind] = true
		}
	}
	for _, p := range pending {
		required[p.Kind] = true
	}
	have := make(map[uint16]shareTagFile, len(tags))
	for _, t := range tags {
		have[t.Kind] = t
	}
	var missing []uint16
	for _, kind := range orderedKinds(required) {
		if _, ok := have[kind]; !ok {
			missing = append(missing, kind)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("--bundle is missing kind(s) %v; it must cover every kind in the pending window", missing)
	}
	return have, nil
}

// publishBundle writes the bundle as the enrolled generation. It refuses,
// before any write, unless the bundle covers the pending window, the base
// kinds, and every kind already enrolled.
func publishBundle(session, keyDir string, tags, pending []shareTagFile) error {
	st, err := loadShareState(keyDir)
	if err != nil {
		return err
	}
	if err := st.refuseIfConfined(); err != nil {
		return err
	}
	have, err := checkBundleCoverage(st, tags, pending)
	if err != nil {
		return err
	}
	ordered := make([]shareTagFile, 0, len(pending))
	for _, p := range pending {
		ordered = append(ordered, have[p.Kind])
	}
	raw, err := json.MarshalIndent(enrolledGeneration{Tags: ordered}, "", "  ")
	if err != nil {
		return err
	}
	_, enrolledPath := sharePaths(keyDir)
	if err := writeStateFile(enrolledPath, raw); err != nil {
		return err
	}
	p, _ := sharePaths(keyDir)
	if err := removeStateLeaf(p); err != nil {
		return err
	}
	if err := removeStateLeaf(filepath.Join(keyDir, stagedName)); err != nil {
		return err
	}
	return nil
}

// enrollablePending is the pending window a tag or bundle may sign. It
// heals crash leftovers first, and refuses a missing or unreadable window.
func enrollablePending(session, keyDir string, st *shareState, dry bool) ([]shareTagFile, int, error) {
	if st.Pending.State == leafAbsent {
		if st.Enrolled.Gen != nil && len(st.Enrolled.Gen.Tags) > 0 {
			return nil, protocol.ExitActionRequired, fmt.Errorf("no pending window: the enrolled grants are current; to change the binding, run share --target --relay without --bundle")
		}
		return nil, protocol.ExitActionRequired, fmt.Errorf("no pending window: run `amq-remote share --session %s --renew` first", session)
	}
	if st.Pending.Err != nil {
		return nil, protocol.ExitActionRequired, st.Pending.Err
	}
	var st2 *shareState
	var err error
	if dry {
		st2, err = st.afterReconcile(session)
	} else {
		if err = reconcileStagedState(session, keyDir, st); err == nil {
			st2, err = loadShareState(keyDir)
		}
	}
	if err != nil {
		return nil, protocol.ExitActionRequired, err
	}
	if err := st2.refuseIfConfined(); err != nil {
		return nil, protocol.ExitActionRequired, err
	}
	if st2.Pending.State == leafAbsent {
		return nil, protocol.ExitActionRequired, fmt.Errorf("no pending window: the current generation already covers it; run `amq-remote share --session %s` for the enrolled state", session)
	}
	if st2.Pending.Err != nil {
		return nil, protocol.ExitActionRequired, st2.Pending.Err
	}
	return st2.Pending.Tags, 0, nil
}

// matchShareTag checks one tag against the pending window and the body key.
func matchShareTag(tf *shareTagFile, pending []shareTagFile, k *bodykey.BodyKey) (int, error) {
	var match *shareTagFile
	for i := range pending {
		if pending[i].Kind == tf.Kind {
			match = &pending[i]
			break
		}
	}
	if match == nil {
		return protocol.ExitActionRequired, fmt.Errorf("tag kind %d is not in the pending window set; rerun `share --renew`", tf.Kind)
	}
	if tf.Conditions != match.Conditions {
		return protocol.ExitActionRequired, fmt.Errorf("tag conditions %q do not match the pending window %q for kind %d; rerun `share --renew` to reprint", tf.Conditions, match.Conditions, tf.Kind)
	}
	tag := bodykey.AuthTag{OwnerPubKey: tf.OwnerPubKey, Conditions: tf.Conditions}
	if err := tag.SetSigHex(tf.Sig); err != nil {
		return protocol.ExitUsage, err
	}
	if k == nil {
		return protocol.ExitActionRequired, fmt.Errorf("owner tag rejected: there is no body key, and the new one a real run mints matches no existing owner tag")
	}
	if err := tag.Verify(k.PublicKeyHex()); err != nil {
		return protocol.ExitActionRequired, fmt.Errorf("owner tag rejected: %w", err)
	}
	if err := tag.Satisfies(tf.Kind, time.Now().Add(time.Minute).Unix()); err != nil {
		return protocol.ExitActionRequired, fmt.Errorf("owner tag conditions rejected for kind %d: %v", tf.Kind, err)
	}
	return 0, nil
}

// writeRelayShare records the enrolled session in the manifest relay block.
// The owner public key comes from the enrolled tags. The human nsec is never
// read. An existing share for the same target keeps its DM and native fields
// unless the binding names new ones.
func writeRelayShare(root, session string, bind relayBinding, keyDir string) (int, error) {
	st, err := loadShareState(keyDir)
	if err != nil {
		return protocol.ExitActionRequired, err
	}
	if err := st.refuseIfConfined(); err != nil {
		return protocol.ExitActionRequired, err
	}
	owner, err := bind.enrolledOwner(session, st)
	if err != nil {
		return protocol.ExitActionRequired, err
	}
	if !lock.AdvisoryLockAvailable() {
		return protocol.ExitActionRequired, errNoManifestLock
	}
	path := manifest.DefaultPath(filepath.Join(root, stateDirName))
	var code int
	err = lock.WithExclusiveFileLock(path+".lock", func() error {
		var bindErr error
		code, bindErr = bindManifest(path, session, bind, owner)
		return bindErr
	})
	if err != nil && code == 0 {
		return protocol.ExitActionRequired, err
	}
	return code, err
}

// previewRelayShare is the --dry-run of a bind: the same checks as
// writeRelayShare, with no write. A bind needs no owner signature, so it
// prints no window.
func previewRelayShare(root, session string, bind relayBinding, st *shareState, stdout io.Writer) (int, error) {
	owner, err := bind.enrolledOwner(session, st)
	if err != nil {
		return protocol.ExitActionRequired, err
	}
	if !lock.AdvisoryLockAvailable() {
		return protocol.ExitActionRequired, errNoManifestLock // the bind would refuse
	}
	if _, code, err := prepareManifest(manifest.DefaultPath(filepath.Join(root, stateDirName)), session, bind, owner); err != nil {
		return code, err
	}
	say(stdout, "dry-run: would bind target %s to session %s in the manifest; the enrolled grants cover it, so there is nothing to sign", bind.target, session)
	return 0, nil
}

// enrolledOwner is the one owner of the enrolled generation, which must
// hold every grant the binding needs.
func (b relayBinding) enrolledOwner(session string, st *shareState) (string, error) {
	if st.Enrolled.Err != nil {
		return "", st.Enrolled.Err
	}
	if st.Enrolled.Gen == nil || len(st.Enrolled.Gen.Tags) == 0 {
		return "", fmt.Errorf("no enrolled generation for session %s", session)
	}
	owner := st.Enrolled.Gen.Tags[0].OwnerPubKey
	for _, t := range st.Enrolled.Gen.Tags[1:] {
		if t.OwnerPubKey != owner {
			return "", fmt.Errorf("enrolled tags name more than one owner")
		}
	}
	return owner, b.requireGrants(session, st.Enrolled.Gen.Tags)
}

// bindManifest loads, updates, and publishes the relay block. The caller
// holds the manifest lock for this whole transaction. An existing share is
// left unchanged unless its target, session, and owner already match.
func bindManifest(path, session string, bind relayBinding, owner string) (int, error) {
	f, code, err := prepareManifest(path, session, bind, owner)
	if err != nil {
		return code, err
	}
	if err := manifest.Write(path, f); err != nil {
		return protocol.ExitActionRequired, err
	}
	return 0, nil
}

// relayBinding is what `share --target --relay` writes into the manifest
// relay block. A DM channel and native session, when given, turn on owner DM
// commands for the share.
type relayBinding struct {
	target, relayURL         string
	dmChannel, nativeSession string
	minEvidence              string
	presence                 string // display name; turns on presence
}

// errNoManifestLock refuses a manifest bind on a platform without an
// advisory file lock.
var errNoManifestLock = errors.New("refusing to update the manifest without an advisory file lock")

// requireGrants refuses a DM or presence binding when the tags lack that
// surface's kinds: serve would keep that surface closed.
func (b relayBinding) requireGrants(session string, tags []shareTagFile) error {
	have := byKind(tags)
	for _, need := range []struct{ flag, surface, value string }{
		{"--dm-channel", "buzz-dm", b.dmChannel},
		{"--presence", "buzz-profile", b.presence},
	} {
		if need.value == "" {
			continue
		}
		for _, kind := range shareSurfaces[need.surface] {
			if _, ok := have[kind]; !ok {
				return fmt.Errorf("%s needs the %s grants (kind %d is not signed); run `amq-remote share --session %s --renew --enable %s` and sign that output", need.flag, need.surface, kind, session, need.surface)
			}
		}
	}
	return nil
}

// apply sets the evidence floor, the DM command fields, and presence on a
// share when the binding names them.
// Without them the share keeps its existing fields.
func (b relayBinding) apply(sh *manifest.Share) {
	if b.minEvidence != "" {
		sh.MinEvidence = b.minEvidence
	}
	if b.presence != "" {
		sh.Presence, sh.Name = true, b.presence
	}
	if b.dmChannel != "" {
		sh.DMChannelID, sh.NativeSessionID, sh.Commands = b.dmChannel, b.nativeSession, true
	}
}

// prepareManifest is the read-only half of a relay bind. It refuses a rebind
// whose target, session, or owner does not already match.
func prepareManifest(path, session string, bind relayBinding, owner string) (manifest.File, int, error) {
	target, relayURL := bind.target, bind.relayURL
	f, err := manifest.Load(path)
	if err != nil {
		return manifest.File{}, protocol.ExitActionRequired, err
	}
	found := false
	for _, a := range f.Adapters {
		if a.Target == target {
			found = true
			break
		}
	}
	if !found {
		return manifest.File{}, protocol.ExitActionRequired, fmt.Errorf("manifest has no adapter %q; declare the target before share --target", target)
	}
	entry := manifest.Share{Target: target, Session: session, OwnerPubKey: owner}
	bind.apply(&entry)
	if f.Relay == nil {
		f.SchemaVersion = manifest.RelaySchemaVersion
		f.Relay = &manifest.Relay{URL: relayURL, Shares: []manifest.Share{entry}}
	} else if f.Relay.URL != relayURL {
		return manifest.File{}, protocol.ExitActionRequired, fmt.Errorf("manifest relay url is %s; refusing to replace it with %s", f.Relay.URL, relayURL)
	} else {
		placed := false
		for i := range f.Relay.Shares {
			sh := &f.Relay.Shares[i]
			if sh.Target != target {
				continue
			}
			if sh.Session != session || sh.OwnerPubKey != owner {
				return manifest.File{}, protocol.ExitActionRequired, fmt.Errorf("target %q is already shared as session %q; refusing to rebind", target, sh.Session)
			}
			bind.apply(sh)
			placed = true
			break
		}
		if !placed {
			f.Relay.Shares = append(f.Relay.Shares, entry)
		}
	}
	if err := manifest.Validate(f); err != nil {
		return manifest.File{}, protocol.ExitUsage, err
	}
	return f, 0, nil
}

func sharePaths(keyDir string) (pending, enrolled string) {
	return filepath.Join(keyDir, "share.pending.json"), filepath.Join(keyDir, "share.json")
}

// ---------- State loader: the ONLY reader of the state leaves ----------
//
// Every output branch must see the same state: a dry-run must not print
// signing data the real run refuses, and doctor rows must derive from the
// same subset the mutating path refuses on. One loader, one snapshot, typed
// per-leaf outcomes; consumers branch on the outcome, never re-read.

// leafState is the typed outcome class for one state leaf.
type leafState int

const (
	leafAbsent     leafState = iota // leaf does not exist
	leafOK                          // present and successfully read/parsed
	leafUnreadable                  // present but read or parse failed (Err)
	leafConfined                    // symlinked or non-regular (see Path, leaf.Confinement below)
)

// leafRead is one leaf's typed outcome: absent / ok(value) / unreadable(reason) /
// confined(path). Confinement carries the typed *stateLeafError so every
// remedy string can derive from the outcome instead of prose matching.
type leafRead struct {
	State       leafState
	Path        string
	Err         error           // leafUnreadable: the read/parse failure
	Confinement *stateLeafError // leafConfined: the typed leaf refusal
}

// readable reports whether the leaf's VALUE may be consumed.
func (l *leafRead) readable() bool { return l.State == leafOK }

// confinedErr renders the leaf's confinement as the refusal the mutating
// path prints (the same refusal refuseSymlinkedState produced).
func (l *leafRead) confinedErr() error {
	return protocol.Refuse(protocol.CodeInvalid, "%s", l.Confinement)
}

// shareState is the read-validated snapshot of all five state leaves.
type shareState struct {
	KeyDir  string
	BodyKey leafRead
	BodyPub leafRead
	Pending struct {
		leafRead
		Tags     []shareTagFile
		NotAfter time.Time
	}
	Enrolled struct {
		leafRead
		Gen *enrolledGeneration
	}
	Staged struct {
		leafRead
		Tags map[uint16]shareTagFile
	}
}

// confinedLeaves returns every leaf the loader found confined, in a fixed
// order, so one refusal can name them all.
func (st *shareState) confinedLeaves() []leafRead {
	var out []leafRead
	for _, l := range []leafRead{st.Pending.leafRead, st.Enrolled.leafRead, st.Staged.leafRead, st.BodyPub, st.BodyKey} {
		if l.State == leafConfined {
			out = append(out, l)
		}
	}
	return out
}

// refuseIfConfined is the single confinement gate every command path runs
// immediately after loadShareState: the categorical rule (every state
// leaf, on every command) in one place.
func (st *shareState) refuseIfConfined() error {
	for _, l := range st.confinedLeaves() {
		return l.confinedErr()
	}
	return nil
}

// unreadableLeaves returns every state leaf that is present but unreadable
// (read or parse failure) — the dry-run and doctor surfaces walk this to
// refuse or report exactly where the real mutating path would refuse.
func (st *shareState) unreadableLeaves() []leafRead {
	var out []leafRead
	for _, l := range []leafRead{st.Pending.leafRead, st.Enrolled.leafRead, st.Staged.leafRead} {
		if l.State == leafUnreadable {
			out = append(out, l)
		}
	}
	return out
}

// loadShareState lstat-checks all five state leaves (pending, enrolled,
// staged, body.pub, body.key), reads enrolled, pending and staged ONCE
// each, and returns the typed snapshot. It never writes and never follows
// a confined leaf. This function is the ONLY caller of the three read
// helpers below; every consumer — share, dry-run, renew preview,
// enrollment, publication, doctor — takes the snapshot.
func loadShareState(keyDir string) (*shareState, error) {
	pendingPath, enrolledPath := sharePaths(keyDir)
	stagedPath := filepath.Join(keyDir, stagedName)
	st := &shareState{KeyDir: keyDir}
	leaves := []struct {
		path string
		out  *leafRead
	}{
		{pendingPath, &st.Pending.leafRead},
		{enrolledPath, &st.Enrolled.leafRead},
		{stagedPath, &st.Staged.leafRead},
		{filepath.Join(keyDir, "body.pub"), &st.BodyPub},
		{filepath.Join(keyDir, "body.key"), &st.BodyKey},
	}
	for _, leaf := range leaves {
		leaf.out.Path = leaf.path
		// lstatStateLeaf returns nil for a MISSING leaf (absence is
		// not a confinement), so the loader must classify absence itself —
		// otherwise an empty directory's body.key/body.pub read as leafOK
		// and no consumer ever corrects them (the key leaves are never
		// re-read). All five leaves get a true state here.
		fi, err := os.Lstat(leaf.path)
		switch {
		case errors.Is(err, os.ErrNotExist):
			leaf.out.State = leafAbsent
		case err != nil:
			return nil, err // unexpected lstat failure: propagate
		case fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular():
			leaf.out.State = leafConfined
			leaf.out.Confinement = &stateLeafError{Path: leaf.path, Reason: leafConfinementReason(fi)}
		default:
			leaf.out.State = leafOK
		}
	}
	// The three reads, once each. Absence is a state, not an error; a
	// read/parse failure downgrades the leaf to leafUnreadable with the
	// SAME message text the direct helpers produced.
	if st.Pending.readable() {
		raw, err := os.ReadFile(pendingPath)
		switch {
		case err == nil:
			var doc struct {
				Tags     []shareTagFile `json:"tags"`
				NotAfter int64          `json:"not_after"`
			}
			if jerr := json.Unmarshal(raw, &doc); jerr != nil {
				st.Pending.State = leafUnreadable
				st.Pending.Err = fmt.Errorf("pending state at share.pending.json is invalid: %w", jerr)
			} else if len(doc.Tags) == 0 {
				st.Pending.State = leafUnreadable
				st.Pending.Err = errors.New("pending window carries no tags")
			} else {
				st.Pending.Tags = doc.Tags
				st.Pending.NotAfter = time.Unix(doc.NotAfter, 0)
			}
		case errors.Is(err, os.ErrNotExist):
			st.Pending.State = leafAbsent // vanished between lstat and read
		default:
			st.Pending.State, st.Pending.Err = leafUnreadable, err
		}
	}
	if st.Enrolled.readable() {
		raw, err := os.ReadFile(enrolledPath)
		switch {
		case errors.Is(err, os.ErrNotExist):
			st.Enrolled.State = leafAbsent
		case err != nil:
			st.Enrolled.State, st.Enrolled.Err = leafUnreadable, err
		default:
			var gen enrolledGeneration
			if jerr := json.Unmarshal(raw, &gen); jerr != nil {
				st.Enrolled.State = leafUnreadable
				st.Enrolled.Err = fmt.Errorf("enrolled state at share.json is invalid: %w", jerr)
			} else {
				st.Enrolled.Gen = &gen
			}
		}
	}
	if st.Staged.readable() {
		raw, err := os.ReadFile(stagedPath)
		switch {
		case errors.Is(err, os.ErrNotExist):
			st.Staged.State = leafAbsent
		case err != nil:
			st.Staged.State, st.Staged.Err = leafUnreadable, err
		default:
			var tags []shareTagFile
			if jerr := json.Unmarshal(raw, &tags); jerr != nil {
				st.Staged.State = leafUnreadable
				st.Staged.Err = fmt.Errorf("staged state at %s is invalid: %w", stagedName, jerr)
			} else {
				m := make(map[uint16]shareTagFile, len(tags))
				for _, t := range tags {
					m[t.Kind] = t
				}
				st.Staged.Tags = m
			}
		}
	}
	return st, nil
}

// stagedCorruptRefusal is the ONE refusal text for a corrupt staged leaf,
// shared by the real reconcile path and the dry-run preview so the preview
// refuses with exactly the refusal its comment claims.
func stagedCorruptRefusal(session string, l leafRead) error {
	return protocol.Refuse(protocol.CodeInvalid,
		"staged state at %s is invalid (%v); remedy: remove %s and re-sign the pending preimages (`amq-remote share --session %s` reprints them)",
		l.Path, l.Err, l.Path, session)
}

// enrolledGeneration records the signed tags enrolled for the pending
// generation. Generation identity comes from the tags' own signed
// conditions: renewing mints a new created_at< bound, so a tag belongs to
// the current generation iff its conditions match the pending window for
// its kind. Counting five tags old-plus-new would complete a renewal after
// its first enrollment.
type enrolledGeneration struct {
	Tags []shareTagFile `json:"tags"`
}

func writeSharePending(keyDir string, tags []shareTagFile, notAfter time.Time) error {
	p, _ := sharePaths(keyDir)
	doc := struct {
		Tags     []shareTagFile `json:"tags"`
		NotAfter int64          `json:"not_after"`
	}{tags, notAfter.Unix()}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writeStateFile(p, raw)
}

func writeShareTag(session, keyDir string, tf *shareTagFile) error {
	// Staged publication: signed tags accumulate in share.staged.json; the
	// ACTIVE generation in share.json is untouched
	// until the pending generation is complete for every kind. Only then
	// is the new generation published atomically (tmp+rename) and the
	// pending window consumed. An interrupted enrollment therefore leaves
	// the previous generation fully intact, and no write ever truncates a
	// published file in place.
	//
	// The loader is the only reader. The state may have changed
	// since the caller loaded (enrollment is offline-paced), so this path
	// loads its own snapshot and refuses on confinement or unreadable
	// leaves — corrupt/unreadable enrolled state is never overwritten.
	st, err := loadShareState(keyDir)
	if err != nil {
		return err
	}
	if err := st.refuseIfConfined(); err != nil {
		return err
	}
	if st.Enrolled.Err != nil {
		return st.Enrolled.Err
	}
	var pending []shareTagFile
	if st.Pending.readable() {
		pending = st.Pending.Tags
	} else if st.Pending.Err != nil {
		return st.Pending.Err // malformed pending: never publish over it
	}
	if rerr := reconcileStagedState(session, keyDir, st); rerr != nil {
		return rerr
	}
	if st.Staged.Err != nil {
		return stagedCorruptRefusal(session, st.Staged.leafRead)
	}
	staged := st.Staged.Tags
	if staged == nil {
		staged = map[uint16]shareTagFile{} // absent staged leaf: start the doc
	}
	// The staged doc is keyed by kind; a re-enrollment of the same kind in
	// the same window replaces that staged entry.
	staged[tf.Kind] = *tf

	// Coverage first: a pending window must ask for every base kind AND every
	// kind already
	// enrolled, or publishing it would drop still-valid grants. Such a
	// window never publishes; the operator gets a refusal naming the
	// missing kinds instead of silent staging forever.
	required := map[uint16]bool{}
	for _, kind := range bodykey.ShareKinds {
		required[kind] = true
	}
	if st.Enrolled.Gen != nil {
		for _, t := range st.Enrolled.Gen.Tags {
			required[t.Kind] = true
		}
	}
	var missing []uint16
	for _, kind := range orderedKinds(required) {
		if pendingTagForKind(pending, kind) == nil {
			missing = append(missing, kind)
		}
	}
	if len(missing) > 0 {
		return protocol.Refuse(protocol.CodeInvalid,
			"pending window at share.pending.json does not cover every kind in ShareKinds and every enrolled kind (missing %v); publication is refused because it would drop still-valid tags — remedy: remove share.pending.json and run `amq-remote share --session %s --renew` for a fresh full window",
			missing, session)
	}
	// Completion: one staged tag, with the window's conditions, for every
	// kind the pending window asks for (the base kinds plus any enabled
	// surface). A complete-but-in-progress renewal just stages.
	complete := true
	for _, p := range pending {
		t, ok := staged[p.Kind]
		if !ok || p.Conditions != t.Conditions {
			complete = false
			break
		}
	}
	if !complete {
		return writeShareStaged(keyDir, staged)
	}

	// Publish: the new generation is exactly the staged tags, one per
	// window kind (enforced above). share.json is single-generation
	// from here: the staged replacement supersedes every prior tag of its
	// kind, so nothing still-valid is dropped.
	doc := struct {
		Tags []shareTagFile `json:"tags"`
	}{make([]shareTagFile, 0, len(staged))}
	for _, p := range pending {
		doc.Tags = append(doc.Tags, staged[p.Kind])
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	_, enrolledPath := sharePaths(keyDir)
	if err := writeStateFile(enrolledPath, raw); err != nil {
		return err
	}
	// The generation is committed (renamed into place); the pending and
	// staged files are cleanup. Failures are propagated with the
	// committed-state distinction: the caller must know the publication
	// succeeded even if cleanup did not.
	p, _ := sharePaths(keyDir)
	if err := removeStateLeaf(p); err != nil {
		return err
	}
	stagedPath := filepath.Join(keyDir, stagedName)
	if err := removeStateLeaf(stagedPath); err != nil {
		return err
	}
	return nil
}

// removeStateLeaf removes one state leaf, propagating failures with the
// committed-state distinction: the publication has already been renamed into
// place, so a failed cleanup must reach the
// operator without suggesting the generation is lost.
func removeStateLeaf(path string) error {
	err := os.Remove(path)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	// No fallback: a failed removal propagates with the committed-state
	// text for every file shape; os.Remove already removes an empty
	// directory itself, so no empty-directory fallback is needed.
	return fmt.Errorf("cleanup after publication: removing %s: %w (published generation is committed)", path, err)
}

// stagedName is the accumulation file for signed-but-unpublished tags.
const stagedName = "share.staged.json"

// reportStagedState is doctor's read-only view of the same leftovers:
// it detects what reconcileStagedState would heal or refuse and returns
// the row text ("" when nothing is stale), but NEVER writes, deletes or
// renames anything (doctor reports the leftover with the remedy "run
// amq-remote share to reconcile"). It consumes the loader snapshot; the
// staged outcome is typed, never substring-matched from prose.
func reportStagedState(root, session, keyDir string, st *shareState) string {
	stagedPath := filepath.Join(keyDir, stagedName)
	switch st.Staged.State {
	case leafConfined:
		// The remedy must be EXECUTABLE and derives from the typed
		// outcome, not a hardcoded shape.
		return st.Staged.Confinement.Error() + "; " + confinedLeafRemedy(st.Staged.leafRead) + ", then run `" + shareCommand(root, session, "") + "` to reconcile"
	case leafUnreadable:
		return "staged state at " + stagedPath + " is invalid (" + st.Staged.Err.Error() + "); remedy: remove " + stagedPath + " and re-sign the pending preimages (`" + shareCommand(root, session, "") + "` reprints them)"
	}
	raw := stagedTags(st)
	if st.Enrolled.Gen != nil && st.Pending.readable() && genCoversPendingWindow(st.Enrolled.Gen, st.Pending.Tags) {
		leftover := st.Staged.State == leafOK
		pendingPath, _ := sharePaths(keyDir)
		if pendingExists(pendingPath) {
			leftover = true
		}
		if leftover {
			return "published generation already covers the pending window; stale pending/staged leftovers remain; remedy: run `" + shareCommand(root, session, "") + "` to reconcile"
		}
		return ""
	}
	// Window in progress: report superseded staged entries if any.
	if st.Staged.State == leafOK && st.Pending.readable() {
		conds := map[uint16]string{}
		for _, p := range st.Pending.Tags {
			conds[p.Kind] = p.Conditions
		}
		stale := 0
		for _, t := range raw {
			if conds[t.Kind] != t.Conditions {
				stale++
			}
		}
		if stale > 0 {
			return fmt.Sprintf("%d staged entr%s superseded by the current window; remedy: run `%s` to reconcile", stale, pluralYIes(stale), shareCommand(root, session, ""))
		}
	}
	return ""
}

// confinedLeafRemedy derives the removal remedy from the leaf's SHAPE as
// the typed error recorded it (a symlink and a FIFO need different
// words; a directory a third).
func confinedLeafRemedy(l leafRead) string {
	switch {
	case l.Confinement != nil && strings.Contains(l.Confinement.Reason, "symlink"):
		return "remove the symlink at " + l.Path
	case l.Confinement != nil && strings.Contains(l.Confinement.Reason, "not a regular file"):
		return "remove " + l.Path + " (it is not a regular file)"
	default:
		return "remove " + l.Path
	}
}

// stagedTags returns the staged tags as a slice (loader snapshot; empty
// when the leaf is absent or unreadable — callers gate on the outcome).
func stagedTags(st *shareState) []shareTagFile {
	if st.Staged.State != leafOK {
		return nil
	}
	out := make([]shareTagFile, 0, len(st.Staged.Tags))
	for _, kind := range orderedKinds(st.Staged.Tags) {
		out = append(out, st.Staged.Tags[kind])
	}
	return out
}

func pluralYIes(n int) string {
	if n == 1 {
		return "y"
	}
	return "ies"
}

func pendingExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func genCoversPendingWindow(gen *enrolledGeneration, pending []shareTagFile) bool {
	return gen != nil && len(gen.Tags) > 0 &&
		func() bool {
			byKind := map[uint16]string{}
			for _, t := range gen.Tags {
				byKind[t.Kind] = t.Conditions
			}
			if len(byKind) < len(pending) {
				return false
			}
			for _, p := range pending {
				if byKind[p.Kind] != p.Conditions {
					return false
				}
			}
			return true
		}()
}

// reconcileStagedState heals or refuses leftovers, inside share, enroll
// and renew — explicit operator actions on exactly that state (doctor is
// REPORT-ONLY; it never deletes or rewrites anything, per the "cleanup is
// explicit" constraint):
//   - a complete new generation with pending/staged still on disk (crash
//     between publication and cleanup) is reconciled by removing them —
//     the publication is already the committed state;
//   - staged entries whose conditions do not match the current pending
//     window (superseded by a later --renew) are dropped;
//   - a corrupt staged file is refused with the file named and the
//     remedy (remove it, re-sign) instead of an unrecoverable error.
//
// Doctor uses reportStagedState: same detection, zero mutation.
func reconcileStagedState(session, keyDir string, st *shareState) error {
	plan, err := planStagedState(session, st)
	if err != nil {
		return err
	}
	if plan.dropPending {
		p, _ := sharePaths(keyDir)
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			// The publication already happened: this is the committed
			// state, so cleanup failures propagate and never roll back.
			return fmt.Errorf("cleanup after publication: removing %s: %w (published generation is committed)", p, err)
		}
	}
	if plan.dropStaged {
		stagedPath := filepath.Join(keyDir, stagedName)
		if err := os.Remove(stagedPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("cleanup after publication: removing %s: %w (published generation is committed)", stagedPath, err)
		}
	}
	if plan.rewriteStaged {
		return writeShareStaged(keyDir, byKind(plan.keptStaged))
	}
	return nil
}

// stagedPlan is what reconcileStagedState would change, computed without
// touching disk.
type stagedPlan struct {
	dropPending, dropStaged, rewriteStaged bool
	keptStaged                             []shareTagFile
}

// planStagedState decides the reconcile effects for a loaded snapshot, or
// the refusal reconcile would return.
func planStagedState(session string, st *shareState) (stagedPlan, error) {
	var plan stagedPlan
	if st.Pending.Err != nil {
		return plan, st.Pending.Err // malformed pending: refuse everywhere
	}
	var pending []shareTagFile
	if st.Pending.readable() {
		pending = st.Pending.Tags
	}
	genCoversPending := st.Pending.readable() && genCoversPendingWindow(st.Enrolled.Gen, pending)
	if st.Staged.Err != nil {
		return plan, stagedCorruptRefusal(session, st.Staged.leafRead)
	}
	if st.Staged.State == leafOK {
		if genCoversPending {
			// Crash leftovers after publication: pending and staged are
			// both stale; the published generation is the authority.
			plan.dropPending, plan.dropStaged = true, true
			return plan, nil
		}
		// Drop staged entries superseded by the current pending window.
		conds := map[uint16]string{}
		for _, p := range pending {
			conds[p.Kind] = p.Conditions
		}
		tags := stagedTags(st)
		kept := make([]shareTagFile, 0, len(tags))
		for _, t := range tags {
			if conds[t.Kind] == t.Conditions {
				kept = append(kept, t)
			}
		}
		if len(kept) != len(tags) {
			plan.rewriteStaged, plan.keptStaged = true, kept
			return plan, nil
		}
	}
	// Staged absent but pending remains after publication (crash between
	// the two removes): pending is stale too.
	plan.dropPending = genCoversPending
	return plan, nil
}

// afterReconcile is the snapshot a real run reloads once reconcile has
// written its plan, built without writing.
func (st *shareState) afterReconcile(session string) (*shareState, error) {
	plan, err := planStagedState(session, st)
	if err != nil {
		return nil, err
	}
	c := *st
	if plan.dropPending {
		c.Pending.leafRead = leafRead{State: leafAbsent, Path: st.Pending.Path}
		c.Pending.Tags, c.Pending.NotAfter = nil, time.Time{}
	}
	if plan.dropStaged {
		c.Staged.leafRead = leafRead{State: leafAbsent, Path: st.Staged.Path}
		c.Staged.Tags = nil
	}
	if plan.rewriteStaged {
		c.Staged.Tags = byKind(plan.keptStaged)
	}
	return &c, nil
}

// byKind converts a tag slice to the staged map shape.
func byKind(tags []shareTagFile) map[uint16]shareTagFile {
	m := make(map[uint16]shareTagFile, len(tags))
	for _, t := range tags {
		m[t.Kind] = t
	}
	return m
}

func writeShareStaged(keyDir string, staged map[uint16]shareTagFile) error {
	tags := make([]shareTagFile, 0, len(staged))
	for _, kind := range orderedKinds(staged) {
		tags = append(tags, staged[kind])
	}
	raw, err := json.MarshalIndent(tags, "", "  ")
	if err != nil {
		return err
	}
	if err := writeStateFile(filepath.Join(keyDir, stagedName), raw); err != nil {
		return err
	}
	return nil
}

// writeStateFile publishes one state file through fsq.WriteStateFile: tmp +
// fsync + directory sync around the rename, so a crash never truncates the
// target and the publication is durable, not merely atomically visible: the
// parent directory is synced too, so cleanup cannot remove recovery state
// before the publication is durably named. The directory above the file's
// own anchors the write, so the file's directory is never a followed link.
func writeStateFile(path string, raw []byte) error {
	dir, name := filepath.Dir(path), filepath.Base(path)
	if _, err := fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(filepath.Base(dir), name), raw, 0o600); err != nil {
		return fmt.Errorf("atomic write %s: %w", path, err)
	}
	return nil
}

func pendingKey(kind uint16, conditions string) string {
	return fmt.Sprintf("%d\x00%s", kind, conditions)
}

// outstandingPending returns the pending tags not yet enrolled for the
// current generation — the preimages the owner still has to sign.
func outstandingPending(pending []shareTagFile, staged map[uint16]shareTagFile, gen *enrolledGeneration) []shareTagFile {
	enrolledConds := map[string]bool{}
	// Staged tags count as signed progress: the owner does not re-sign a
	// tag the CLI already holds for this window.
	for _, t := range staged {
		enrolledConds[pendingKey(t.Kind, t.Conditions)] = true
	}
	if gen != nil {
		for _, t := range gen.Tags {
			enrolledConds[pendingKey(t.Kind, t.Conditions)] = true
		}
	}
	out := make([]shareTagFile, 0, len(pending))
	for _, p := range pending {
		if !enrolledConds[pendingKey(p.Kind, p.Conditions)] {
			out = append(out, p)
		}
	}
	return out
}

// maxPendingBound returns the largest created_at< bound across tags, pending
// or enrolled.
func maxPendingBound(tags []shareTagFile) int64 {
	var max int64
	for _, t := range tags {
		if exp, err := enrolledExpiry(t); err == nil && exp.Unix() > max {
			max = exp.Unix()
		}
	}
	return max
}

func pendingTagForKind(pending []shareTagFile, kind uint16) *shareTagFile {
	for i := range pending {
		if pending[i].Kind == kind {
			return &pending[i]
		}
	}
	return nil
}

// enrolledExpiry derives the expiry of one enrolled tag from its OWN signed
// conditions (the created_at< bound is part of the signature) — one
// authority, no second writable not_after field to drift.
func enrolledExpiry(tf shareTagFile) (time.Time, error) {
	conds, err := bodykey.ParseConditions(tf.Conditions)
	if err != nil {
		return time.Time{}, err
	}
	for _, c := range conds {
		if c.CreatedLt != nil {
			return time.Unix(int64(*c.CreatedLt), 0), nil
		}
	}
	return time.Time{}, errors.New("conditions carry no created_at< bound")
}

func printSharePending(w io.Writer, session string, k *bodykey.BodyKey, tags []shareTagFile, notAfter time.Time) {
	say(w, "session:     %s", session)
	say(w, "body-pubkey: %s", k.PublicKeyHex())
	if !notAfter.IsZero() {
		say(w, "expires:     %s", notAfter.UTC().Format(time.RFC3339))
	} else if len(tags) > 0 {
		if exp, err := enrolledExpiry(tags[0]); err == nil {
			say(w, "expires:     %s (pending window)", exp.UTC().Format(time.RFC3339))
		}
	}
	for _, t := range tags {
		say(w, "kind %d preimage: %s", t.Kind, k.PreimageHex(t.Conditions))
		say(w, "kind %d conditions: %s", t.Kind, t.Conditions)
	}
}

// printShareOutstanding prints the still-outstanding preimages of the
// current pending generation plus the state of what is already enrolled.
func printShareOutstanding(w io.Writer, session string, k *bodykey.BodyKey, outstanding []shareTagFile, staged map[uint16]shareTagFile, pending []shareTagFile, gen *enrolledGeneration) {
	say(w, "session:     %s", session)
	say(w, "body-pubkey: %s", k.PublicKeyHex())
	if gen != nil {
		for _, t := range gen.Tags {
			if exp, err := enrolledExpiry(t); err == nil {
				say(w, "kind %d: enrolled, expires %s", t.Kind, exp.UTC().Format(time.RFC3339))
			}
		}
	}
	// Only staged entries matching the CURRENT pending window are signed
	// progress; a stale entry (superseded by a later
	// --renew) is never presented as signed.
	conds := map[uint16]string{}
	for _, p := range pending {
		conds[p.Kind] = p.Conditions
	}
	for _, t := range staged {
		if conds[t.Kind] == t.Conditions {
			say(w, "kind %d: signed, staged until the generation completes", t.Kind)
		}
	}
	if len(outstanding) == 0 {
		return
	}
	say(w, "outstanding preimages (%d kind(s) still unsigned):", len(outstanding))
	for _, t := range outstanding {
		say(w, "kind %d preimage: %s", t.Kind, k.PreimageHex(t.Conditions))
		say(w, "kind %d conditions: %s", t.Kind, t.Conditions)
	}
}

func printShareEnrolled(w io.Writer, session string, k *bodykey.BodyKey, tags []shareTagFile) {
	say(w, "session:     %s", session)
	say(w, "body-pubkey: %s", k.PublicKeyHex())
	for _, t := range tags {
		exp, err := enrolledExpiry(t)
		if err != nil {
			say(w, "kind %d: enrolled, conditions unreadable: %v", t.Kind, err)
			continue
		}
		say(w, "kind %d: enrolled, expires %s", t.Kind, exp.UTC().Format(time.RFC3339))
	}
}

func printShareDryRun(w io.Writer, session string, k *bodykey.BodyKey, days int, enable []uint16) {
	notAfter := time.Now().Add(time.Duration(days) * 24 * time.Hour)
	say(w, "session:     %s (dry-run)", session)
	say(w, "body-pubkey: %s", k.PublicKeyHex())
	say(w, "(illustrative fresh %d-day window; nothing was written and these preimages are NOT enrollable — run a real share to mint the window)", days)
	for _, kind := range windowKinds(&shareState{}, enable) {
		conds := bodykey.ShareConditions(kind, notAfter.Unix())
		say(w, "kind %d preimage: %s", kind, k.PreimageHex(conds))
		say(w, "kind %d conditions: %s", kind, conds)
	}
}

// shareCommand is the share command a doctor remedy names, with the root
// doctor checked: doctor also runs in a shell without AM_ROOT, where a
// command without --root would fail.
func shareCommand(root, session, extra string) string {
	cmd := "amq-remote share --session " + session
	if extra != "" {
		cmd += " " + extra
	}
	return cmd + " --root " + shQuote(root)
}

// doctorShareInspection is the doctor surface for body identity: it reports
// mint/enrolled/expiry state per session key dir and warns 7 days before
// the signed window expires. Expiry comes from the signed conditions, so a
// zero/unset field cannot make a fresh enrollment read as expired. An
// enrolled-but-incomplete generation is reported as such.
func doctorShareInspection(root string) map[string]any {
	keysRoot := filepath.Join(root, stateDirName, "keys")
	entries, err := os.ReadDir(keysRoot)
	if err != nil {
		return nil
	}
	out := map[string]any{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		keyDir := filepath.Join(keysRoot, e.Name())
		info := map[string]any{}
		// ONE loader snapshot per session; every row derives from
		// its typed outcomes.
		st, lerr := loadShareState(keyDir)
		if lerr != nil {
			info["attestation_error"] = lerr.Error()
			out[e.Name()] = info
			continue
		}
		// Confined state leaves (enrolled/pending/staged) surface as the
		// attestation_error row: the typed refusal names the leaf (doctor
		// reports a symlinked state leaf by name). body.pub stays its own
		// body_pub_error row below.
		confined, progressKnownLater := false, true
		for _, l := range st.confinedLeaves() {
			if strings.HasSuffix(l.Path, "body.pub") {
				continue // its own body_pub_error row below
			}
			if strings.HasSuffix(l.Path, stagedName) {
				// Staged confinement keeps its own row + executable remedy
				// and still completes the diagnostic.
				info["staged_error"] = l.Confinement.Error() + "; " + confinedLeafRemedy(l) + ", then run `" + shareCommand(root, e.Name(), "") + "` to reconcile"
				progressKnownLater = false
				continue
			}
			info["attestation_error"] = l.Confinement.Error()
			out[e.Name()] = info
			confined = true
			break
		}
		if confined {
			out[e.Name()] = info
			continue
		}
		// The body.pub check runs BEFORE the key-presence branch: it must
		// be reachable when body.key is absent, or the mint remedy would
		// hide a confined leaf. The remedy derives from the leaf SHAPE;
		// when the key is absent the mint step is named only AFTER the leaf
		// is repaired.
		if st.BodyPub.State == leafConfined {
			info["body_pub_error"] = st.BodyPub.Confinement.Error()
			info["remedy"] = confinedLeafRemedy(st.BodyPub) + ", then re-run share/renew"
		}
		k, kerr := bodykey.Load(filepath.Join(keyDir, "body.key"))
		if kerr != nil {
			if errors.Is(kerr, os.ErrNotExist) {
				info["key_error"] = kerr.Error()
				if _, confined := info["body_pub_error"]; confined {
					// Mint would refuse (exit 6) until the leaf is repaired:
					// keep the remedy executable.
					info["remedy"] = confinedLeafRemedy(st.BodyPub) + ", then run `" + shareCommand(root, e.Name(), "") + "` to mint the key"
				} else {
					info["remedy"] = "run `" + shareCommand(root, e.Name(), "") + "` to mint one"
				}
			} else {
				// Corrupt/unusable key: never point at --renew — a new
				// window signed under a replacement key would not match
				// the enrolled credentials. Operator inspection first.
				info["key_error"] = kerr.Error()
				info["remedy"] = "inspect the key directory by hand; do NOT renew over a broken key"
			}
			out[e.Name()] = info
			continue
		}
		info["body_pubkey"] = k.PublicKeyHex()
		if st.Enrolled.Err != nil {
			// Name the file in leaf errors, typed from the loader outcome.
			info["attestation_error"] = st.Enrolled.Err.Error()
			out[e.Name()] = info
			continue
		}
		gen := st.Enrolled.Gen
		// Outstanding pending preimages are visible in BOTH branches: a
		// half-finished renewal keeps every old tag, so the enrolled tag
		// count alone cannot distinguish it from a healthy enrollment.
		// While unsigned preimages remain, the remedy is always plain
		// `share`, never `--renew` — renewing rotates the
		// window and strands preimages the owner may already be signing.
		if st.Pending.Err != nil {
			// Malformed pending state is surfaced, never treated as absence
			// (doctor must not report a healthy state over a corrupt
			// window).
			info["attestation_error"] = st.Pending.Err.Error()
			out[e.Name()] = info
			continue
		}
		pendingTags := st.Pending.Tags
		outstanding := 0
		// progressKnown is a tri-state: progress over the staged
		// leaf is only reported when the leaf was actually read. An
		// unreadable staged leaf (corrupt or confined) sets it false —
		// doctor then reports "progress unknown" and never a signed count
		// it did not read, and the renewal-in-progress warning/attestation
		// paths that a zero default would fabricate are suppressed.
		progressKnown := true
		// Doctor is REPORT-ONLY: a diagnostic never deletes or rewrites state
		// (CLAUDE.md: cleanup is
		// explicit). Leftovers are reported as a row with the reconcile
		// remedy; the deletion runs only inside share/enroll/renew.
		// The leftover row is ADDITIVE — it joins the report and the
		// attestation/expiry/per-kind rows are still
		// emitted (an expired generation with leftovers must still say
		// expired). Only a genuine corrupt-staged refusal continues early,
		// and even that keeps the rows computed so far.
		leftoverRow := reportStagedState(root, e.Name(), keyDir, st)
		stagedUnusable := st.Staged.State == leafUnreadable || st.Staged.State == leafConfined || !progressKnownLater
		if stagedUnusable {
			// Corrupt or confined staged: surface the refusal and still
			// complete the diagnostic (attestation/expiry below). Progress
			// over unreadable state is UNKNOWN: no signed count is
			// printed and the renew remedy is suppressed — an unreadable
			// staged leaf must never read as a completed renewal.
			info["staged_error"] = leftoverRow
			progressKnown = false
		} else if leftoverRow != "" {
			info["leftover"] = leftoverRow
		}
		if progressKnown {
			outstanding = len(outstandingPending(pendingTags, st.Staged.Tags, gen))
		}
		if gen != nil && len(gen.Tags) > 0 {
			reportEnrolledGeneration(info, root, e.Name(), gen, pendingTags, outstanding, progressKnown)
			out[e.Name()] = info
			continue
		}
		if st.Pending.readable() && progressKnown {
			info["attestation"] = fmt.Sprintf("pending: %d of %d kinds signed (staged)", len(pendingTags)-outstanding, len(pendingTags))
		} else if st.Pending.readable() && !progressKnown {
			// Progress over unreadable staged state is UNKNOWN —
			// "pending: 5 of 5" over a corrupt leaf fabricated completion.
			info["attestation"] = "pending: progress unknown (staged state unreadable: see staged_error)"
			// A pending window alone proves a renewal is in
			// progress — the warning survives even when the count is
			// unknown; only a fabricated count is forbidden.
			if len(pendingTags) > 0 {
				info["warning"] = "renewal in progress: preimage count unknown (staged state unreadable); run `" + shareCommand(root, e.Name(), "") + "` to reprint the preimages (do NOT renew: renewing rotates the window and the still-unsigned preimages)"
			}
		} else {
			info["attestation"] = "missing: run `" + shareCommand(root, e.Name(), "") + "`"
		}
		// A refusal at the staged leaf (corrupt or symlinked) is an ERROR
		// row, not an attestation state — it must never overwrite the
		// attestation line computed above (rows are additive; only the
		// attestation FACT itself may occupy "attestation").
		out[e.Name()] = info
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// reportEnrolledGeneration adds the attestation, per-kind expiry and expiry
// warning rows of an enrolled generation to info.
func reportEnrolledGeneration(info map[string]any, root, session string, gen *enrolledGeneration, pendingTags []shareTagFile, outstanding int, progressKnown bool) {
	const warnHorizon = 7 * 24 * time.Hour
	perKind := map[string]any{}
	earliest := time.Time{}
	for _, t := range gen.Tags {
		exp, err := enrolledExpiry(t)
		if err != nil {
			perKind[fmt.Sprint(t.Kind)] = map[string]string{"error": err.Error()}
			continue
		}
		perKind[fmt.Sprint(t.Kind)] = map[string]string{"expires": exp.UTC().Format(time.RFC3339)}
		if earliest.IsZero() || exp.Before(earliest) {
			earliest = exp
		}
	}
	renewalInProgress := len(pendingTags) > 0
	if renewalInProgress && progressKnown && outstanding > 0 {
		info["attestation"] = fmt.Sprintf("enrolled, renewal in progress: %d of %d kinds signed (staged)", len(pendingTags)-outstanding, len(pendingTags))
		info["warning"] = fmt.Sprintf("renewal in progress: %d preimage(s) still unsigned; run `%s` to reprint them (do NOT renew: renewing rotates the window and the still-unsigned preimages)", outstanding, shareCommand(root, session, ""))
	} else if renewalInProgress && !progressKnown {
		// Whether a renewal is in progress is knowable from
		// the pending window ALONE; only the COUNT needs the staged
		// leaf. The known fact stays; the unknown count is never
		// fabricated, and the do-NOT-renew warning survives.
		info["attestation"] = "enrolled"
		info["progress"] = "unknown: staged state unreadable (see staged_error)"
		info["warning"] = "renewal in progress: preimage count unknown (staged state unreadable); run `" + shareCommand(root, session, "") + "` to reprint the preimages (do NOT renew: renewing rotates the window and the still-unsigned preimages)"
	} else {
		info["attestation"] = "enrolled"
	}
	renewalOutstanding := renewalInProgress && (progressKnown && outstanding > 0 || !progressKnown)
	info["kinds"] = perKind
	if !earliest.IsZero() {
		// The expiry FACT is always emitted — an active generation
		// lapsing mid-renewal is exactly when the
		// alarm matters (the staged shape makes the whole renewal an
		// outage window). Only the REMEDY is conditional: while
		// preimages are outstanding the remedy is plain `share`,
		// never `--renew` (rotating the window would strand the
		// still-unsigned preimages).
		remaining := time.Until(earliest)
		shareRemedy := "run `" + shareCommand(root, session, "--renew") + "`"
		if renewalOutstanding {
			shareRemedy = "run `" + shareCommand(root, session, "") + "` to complete the in-progress renewal"
		} else if !progressKnown {
			// While progress is unknown the renew remedy is
			// suppressed — an unreadable staged leaf may be an
			// in-progress renewal; renewing would rotate the window
			// and strand preimages the owner may already be signing.
			shareRemedy = "run `" + shareCommand(root, session, "") + "` (renewal state unreadable; do NOT renew until the staged leaf is repaired)"
		}
		switch {
		case remaining <= 0:
			info["expiry_warning"] = "expired: " + shareRemedy
		case remaining < warnHorizon:
			info["expiry_warning"] = fmt.Sprintf("expires in %s: %s", remaining.Round(time.Hour), shareRemedy)
		}
	}
}
