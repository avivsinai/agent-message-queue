package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/followup"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/picture"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func runCleanup(args []string) error {
	fs := flag.NewFlagSet("cleanup", flag.ContinueOnError)
	common := addCommonFlags(fs)
	olderFlag := fs.String("tmp-older-than", "", "Duration (e.g. 36h)")
	wakeQuarantineOlderFlag := fs.String(
		"wake-quarantine-older-than",
		"",
		"Remove preserved wake quarantine artifacts and stopped wakes' reload sockets (.wr.*) older than this duration",
	)
	launchJournalFlag := fs.Bool(
		"launch-journal",
		false,
		"Remove one exact stuck managed-launch recovery journal",
	)
	launchExecutionFlag := fs.String("launch-execution", "", "Abandon one exact incomplete native Codex execution")
	ignorePinFlag := fs.Bool("ignore-session-pin", false, "With --launch-execution and explicit --root, ignore a conflicting session pin")
	mailboxFlag := fs.String(
		"mailbox",
		"",
		"Remove one agent mailbox under --root when it holds no unread mail, dead letters, referenced pictures, extension data, or live wake",
	)
	historyOlderFlag := fs.String(
		"history-older-than",
		"",
		"Remove read messages, sent copies, receipts and remote files older than this duration (e.g. 720h)",
	)
	historyMaxFlag := fs.String(
		"history-max-size",
		"",
		"Remove the oldest read messages, sent copies, receipts and remote files until each mailbox's history fits this size (e.g. 100MB)",
	)
	dryRunFlag := fs.Bool("dry-run", false, "Show what would be removed without deleting")
	yesFlag := fs.Bool("yes", false, "Skip confirmation prompt")
	usage := usageWithFlags(
		fs,
		"amq cleanup [--tmp-older-than <duration>] [--wake-quarantine-older-than <duration>] [--history-older-than <duration>] [--history-max-size <size>] [--launch-journal --root <session-root>] [--launch-execution <handle> --root <session-root>] [--mailbox <handle> --root <root>] [--dry-run] [--yes] [options]",
		"--history-older-than and --history-max-size remove history from every agent",
		"mailbox under the root: read messages (inbox/cur), sent copies (outbox/sent),",
		"receipts, and fetched remote files such as images (remote-files), oldest",
		"first by the creation stamp in the message id, else the modification time. A size",
		"(B, KB, MB or GB) bounds each mailbox's history by file size.",
		"Unread mail, dead letters and their receipts, a message whose header does not parse,",
		"messages labeled 'pinned', 'standing-order' or 'standing-order-withdrawn',",
		"their receipts and referrers, all messages on work/* threads and their receipts,",
		"extension data,",
		"every copy of a message that 'amq thread open --max-age 0'",
		"lists as open, or of an open request whose earlier message was removed,",
		"with the replies that ref it, the messages that closed an",
		"obligation whose opener keeps a copy, and a remote file that",
		"unread mail or such a message names as",
		"[image: <path>] are never removed, and nothing is removed unless you run",
		"this command. Messages labeled pinned, standing-order, or standing-order-withdrawn,",
		"and their direct referrers stay until removed by hand. Follow/end records and",
		"the request, closing and replacement evidence of a live follow also stay.",
		"A size bound can remove an image an agent has not opened",
		"yet when no unread or open message names it.",
		"Raw native-capture evidence follows its enabled seat policy. Ordinary",
		"history deletion does not remove it. Only proven, unreferenced raw captures",
		"are pruned, during capture or an approved history cleanup; unknown,",
		"conflicting, and referenced evidence remain available. An unreadable",
		"owner record stops the command before any deletion and names its path.",
		"--history-older-than also removes unparsable follow-up timers set aside as follow-ups/*.bad; an",
		"armed follow-up timer is never removed.",
		"--mailbox uses --root as given and removes <root>/agents/<handle>, with its",
		"read history (inbox/cur), outbox, and receipts. It refuses (exit 6) while",
		"inbox/tmp, inbox/new, any dlq leaf, or extensions/ holds an entry, while",
		"remote-files holds a picture named by unread mail, an open obligation, or",
		"a retryable dead letter, or while a live or uncertain wake holds the handle.",
		"One lock (meta/removing.lock) serializes removals under a root; a picture",
		"send holds the shared side. A second cleanup exits 6 (busy). A dry run,",
		"and a run that finds nothing to remove, write nothing. The mailbox moves to",
		"meta/removing/<handle>-<nonce>, is checked, checked again after 250 ms, and",
		"is put back if anything arrived. A delivery that stalls longer than that",
		"between opening the inbox and publishing can still fail or be removed with",
		"the mailbox. A later run removes a clean tree an interrupted run left there,",
		"and restores one that holds mail to agents/<handle> so it can be drained.",
		"Armed follow-up timers do not block removal; the report counts them.",
		"meta/config.json is not changed: a later local send to the handle recreates",
		"the mailbox and delivers. Remove the handle from the config to make send warn",
		"(or refuse with --strict).",
		"JSON: absent = no live mailbox when the run started; removed = this run",
		"deleted the live mailbox; restored = this run moved a leftover back to",
		"agents/<handle>, which exists at the end; recovered = leftovers deleted;",
		"preserved = where a tree was kept; refusal = why the run exited 6.",
	)
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	executionSelected := flagWasVisited(fs, "launch-execution")
	if executionSelected {
		if *olderFlag != "" || *wakeQuarantineOlderFlag != "" || *historyOlderFlag != "" || *historyMaxFlag != "" || *launchJournalFlag || flagWasVisited(fs, "mailbox") {
			return UsageError("--launch-execution cannot be combined with other cleanup selectors")
		}
		if !common.rootExplicit() {
			return UsageError("--launch-execution requires an explicit --root <session-root>")
		}
		if err := fsq.ValidateHandle(*launchExecutionFlag); err != nil {
			return UsageError("--launch-execution: %v", err)
		}
		return cleanupLaunchExecution(fs, common.Root, *launchExecutionFlag, common.JSON, *dryRunFlag, *yesFlag, *ignorePinFlag)
	}
	if *ignorePinFlag {
		return UsageError("--ignore-session-pin requires --launch-execution")
	}
	mailboxSelected := flagWasVisited(fs, "mailbox")
	historySelected := *historyOlderFlag != "" || *historyMaxFlag != ""
	if *olderFlag == "" && *wakeQuarantineOlderFlag == "" && !historySelected && !*launchJournalFlag && !mailboxSelected {
		return UsageError("one of --tmp-older-than, --wake-quarantine-older-than, --history-older-than, --history-max-size, --launch-journal, --launch-execution, or --mailbox is required")
	}
	if mailboxSelected {
		if *olderFlag != "" || *wakeQuarantineOlderFlag != "" || historySelected || *launchJournalFlag {
			return UsageError("--mailbox cannot be combined with other cleanup selectors")
		}
		if !common.rootExplicit() {
			return UsageError("--mailbox requires an explicit --root <root>")
		}
		handle := *mailboxFlag
		if err := fsq.ValidateHandle(handle); err != nil {
			return UsageError("--mailbox: %v", err)
		}
		if handle == reservedHumanHandle {
			return UsageError("--mailbox %s is reserved for the human operator", handle)
		}
		if handle == strings.TrimSpace(common.Me) {
			return UsageError("--mailbox %s is your own handle (--me/AM_ME)", handle)
		}
		return cleanupMailbox(common.Root, handle, common.JSON, *dryRunFlag, *yesFlag)
	}
	if *launchJournalFlag {
		if *olderFlag != "" || *wakeQuarantineOlderFlag != "" || historySelected {
			return UsageError("--launch-journal cannot be combined with other cleanup selectors")
		}
		if !common.rootExplicit() {
			return UsageError("--launch-journal requires an explicit --root <session-root>")
		}
		return cleanupLaunchJournal(common.Root, common.JSON, *dryRunFlag, *yesFlag)
	}
	var tmpDuration time.Duration
	if *olderFlag != "" {
		var err error
		tmpDuration, err = time.ParseDuration(*olderFlag)
		if err != nil {
			return UsageError("--tmp-older-than: %v", err)
		}
		if tmpDuration <= 0 {
			return UsageError("--tmp-older-than must be > 0")
		}
	}
	var wakeQuarantineDuration time.Duration
	if *wakeQuarantineOlderFlag != "" {
		var err error
		wakeQuarantineDuration, err = time.ParseDuration(*wakeQuarantineOlderFlag)
		if err != nil {
			return UsageError("--wake-quarantine-older-than: %v", err)
		}
		if wakeQuarantineDuration <= 0 {
			return UsageError("--wake-quarantine-older-than must be > 0")
		}
	}
	var historyDuration time.Duration
	if *historyOlderFlag != "" {
		var err error
		historyDuration, err = time.ParseDuration(*historyOlderFlag)
		if err != nil {
			return UsageError("--history-older-than: %v", err)
		}
		if historyDuration <= 0 {
			return UsageError("--history-older-than must be > 0")
		}
	}
	var historyMax int64
	if *historyMaxFlag != "" {
		var err error
		if historyMax, err = parseByteSize(*historyMaxFlag); err != nil {
			return UsageError("--history-max-size: %v", err)
		}
	}
	root := resolveRoot(common.Root)
	now := time.Now()

	var tmpCandidates, incomingTmpCandidates []string
	if *olderFlag != "" {
		var err error
		tmpCandidates, err = fsq.FindTmpFilesOlderThan(root, now.Add(-tmpDuration))
		if err != nil {
			return err
		}
		incomingTmpCandidates, err = findIncomingPictureFiles(root, now.Add(-tmpDuration))
		if err != nil {
			return err
		}
		tmpCandidates = append(tmpCandidates, incomingTmpCandidates...)
	}
	var wakeQuarantineCandidates []wakeQuarantineCleanupCandidate
	if *wakeQuarantineOlderFlag != "" {
		var err error
		wakeQuarantineCandidates, err = findWakeQuarantineOlderThan(
			root,
			now.Add(-wakeQuarantineDuration),
		)
		if err != nil {
			return err
		}
	}
	var historyCandidates []fsq.HistoryFile
	var historyBytes int64
	var refreshHistory func() error
	if historySelected {
		var cutoff time.Time
		if historyDuration > 0 {
			cutoff = now.Add(-historyDuration)
		}
		scan, open, closers, err := openObligationIDs(absPath(root))
		if err != nil {
			return err
		}
		identity, err := fsq.SnapshotDeliveryRoot(absPath(root))
		if err != nil {
			return err
		}
		delivery, err := fsq.OpenDeliveryRoot(absPath(root), identity)
		if err != nil {
			return err
		}
		keptCaptures, keptHistoryFiles, err := instruction.CaptureHistoryIDs(delivery)
		_ = delivery.Close()
		if err != nil {
			return err
		}
		for id := range keptCaptures {
			open[id] = true
		}
		protected, err := followRetentionIDs(absPath(root))
		if err != nil {
			return err
		}
		for _, entry := range scan.Entries {
			if slices.ContainsFunc(entry.Labels, func(label string) bool {
				return label == "pinned" || label == "standing-order" || label == "standing-order-withdrawn"
			}) {
				protected[entry.ID] = true
			}
		}
		// A reply carries all ancestor refs. Only direct refs to the fixed label
		// set extend it, so send --refs does not make a retention hierarchy.
		kept := map[string]bool{}
		for _, entry := range scan.Entries {
			if protected[entry.ID] || slices.ContainsFunc(entry.Refs, func(ref string) bool { return protected[ref] }) {
				kept[entry.ID] = true
			}
		}
		for _, entry := range scan.Entries {
			if !kept[entry.ID] && !strings.HasPrefix(entry.Thread, "work/") {
				continue
			}
			open[entry.ID] = true
			for _, occurrence := range entry.Occurrences {
				open[fsq.HistoryID(filepath.Base(occurrence.Path))] = true
			}
		}
		refreshHistory = func() error {
			images, err := referencedRemoteFiles(root, open)
			if err != nil {
				return err
			}
			candidates, err := fsq.FindHistoryFiles(root, cutoff, historyMax, open, images)
			if err != nil {
				return err
			}
			candidates = slices.DeleteFunc(candidates, func(candidate fsq.HistoryFile) bool {
				return keptHistoryFiles[filepath.Base(candidate.Path)]
			})
			historyCandidates, err = keepClosersOfKeptOpeners(root, candidates, closers, historyIDs(scan))
			if err != nil {
				return err
			}
			if !cutoff.IsZero() {
				bad, err := findQuarantinedFollowUps(root, cutoff)
				if err != nil {
					return err
				}
				historyCandidates = append(historyCandidates, bad...)
			}
			return nil
		}
		if err := refreshHistory(); err != nil {
			return err
		}
	}
	var captureCandidates []string
	var capturePlan []instruction.CapturePruneApproval
	if historySelected {
		var err error
		capturePlan, err = planInstructionHistory(absPath(root), now)
		if err != nil {
			return err
		}
		for _, approval := range capturePlan {
			captureCandidates = append(captureCandidates, approval.Path)
		}
	}
	candidates := append([]string{}, tmpCandidates...)
	candidates = append(candidates, captureCandidates...)
	for _, path := range captureCandidates {
		if info, err := os.Stat(path); err == nil {
			historyBytes += info.Size()
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	for _, candidate := range wakeQuarantineCandidates {
		candidates = append(candidates, candidate.Path)
	}
	for _, candidate := range historyCandidates {
		candidates = append(candidates, candidate.Path)
		historyBytes += candidate.Size
	}
	label := "cleanup artifact(s)"
	if *wakeQuarantineOlderFlag == "" && !historySelected {
		label = "tmp file(s)"
	}
	if len(candidates) == 0 {
		if common.JSON {
			return writeJSON(os.Stdout, map[string]any{
				"removed":    0,
				"candidates": []string{},
				"count":      0,
			})
		}
		if label != "tmp file(s)" {
			return writeStdoutLine("No cleanup artifacts to remove.")
		}
		return writeStdoutLine("No tmp files to remove.")
	}

	if *dryRunFlag {
		if common.JSON {
			return writeJSON(os.Stdout, map[string]any{
				"candidates":    candidates,
				"count":         len(candidates),
				"history_bytes": historyBytes,
			})
		}
		if err := writeStdout("Would remove %d %s%s.\n", len(candidates), label, historyNote(historyBytes)); err != nil {
			return err
		}
		for _, path := range candidates {
			if err := writeStdout("%s\n", path); err != nil {
				return err
			}
		}
		return nil
	}

	if len(captureCandidates) > 0 && !*dryRunFlag {
		if err := guardOwnerProofWrite(root, thread.HumanHandle); err != nil {
			return err
		}
	}
	if !*yesFlag {
		ok, err := confirmPrompt(fmt.Sprintf("Delete %d cleanup artifact(s)?", len(candidates)))
		if err != nil {
			return err
		}
		if !ok {
			if err := writeStdoutLine("Aborted."); err != nil {
				return err
			}
			return nil
		}
	}

	// Admit after confirmation so a pause during the prompt prevents deletion.
	admission, err := admitZapGate(common.Root)
	if err != nil {
		return err
	}
	defer admission.Release()
	confirmedHistory := map[string]bool{}
	for _, candidate := range historyCandidates {
		confirmedHistory[candidate.Path] = true
	}
	removed := 0
	if historySelected {
		identity, err := fsq.SnapshotDeliveryRoot(absPath(root))
		if err != nil {
			return err
		}
		delivery, err := fsq.OpenDeliveryRoot(absPath(root), identity)
		if err != nil {
			return err
		}
		err = delivery.WithMailboxRemovalLock(func() error {
			if err := refreshHistory(); err != nil {
				return err
			}
			historyCandidates = slices.DeleteFunc(historyCandidates, func(candidate fsq.HistoryFile) bool {
				return !confirmedHistory[candidate.Path]
			})
			historyBytes = 0
			for _, path := range captureCandidates {
				if info, err := os.Stat(path); err == nil {
					historyBytes += info.Size()
				} else if !os.IsNotExist(err) {
					return err
				}
			}
			for _, candidate := range historyCandidates {
				historyBytes += candidate.Size
			}
			for _, candidate := range historyCandidates {
				if err := os.Remove(candidate.Path); err != nil && !os.IsNotExist(err) {
					return err
				}
				removed++
			}
			return nil
		})
		_ = delivery.Close()
		if errors.Is(err, fsq.ErrLockBusy) {
			return ActionRequiredError("a picture send or another cleanup holds the mailbox lock on %s; try again", root)
		}
		if err != nil {
			return err
		}
	}

	incomingTmp := make(map[string]bool, len(incomingTmpCandidates))
	for _, path := range incomingTmpCandidates {
		incomingTmp[path] = true
	}
	removeTmp := func() error {
		for _, path := range tmpCandidates {
			if incomingTmp[path] {
				info, err := os.Stat(path)
				if os.IsNotExist(err) {
					continue
				}
				if err != nil {
					return err
				}
				if !info.ModTime().Before(now.Add(-tmpDuration)) {
					continue
				}
			}
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
			removed++
		}
		return nil
	}
	if len(incomingTmpCandidates) > 0 {
		identity, err := fsq.SnapshotDeliveryRoot(absPath(root))
		if err != nil {
			return err
		}
		delivery, err := fsq.OpenDeliveryRoot(absPath(root), identity)
		if err != nil {
			return err
		}
		err = delivery.WithMailboxRemovalLock(removeTmp)
		_ = delivery.Close()
		if errors.Is(err, fsq.ErrLockBusy) {
			return ActionRequiredError("a picture send or another cleanup holds the mailbox lock on %s; try again", root)
		}
		if err != nil {
			return err
		}
	} else if err := removeTmp(); err != nil {
		return err
	}
	for _, candidate := range wakeQuarantineCandidates {
		done, err := removeWakeQuarantineCandidate(root, candidate)
		if err != nil {
			return err
		}
		if done {
			removed++
		}
	}
	if historySelected && len(captureCandidates) > 0 {
		pruned, err := pruneInstructionHistory(absPath(root), now, capturePlan)
		if err != nil {
			return err
		}
		removed += len(pruned)
	}

	if common.JSON {
		return writeJSON(os.Stdout, map[string]any{
			"removed":       removed,
			"history_bytes": historyBytes,
		})
	}
	if err := writeStdout("Removed %d %s%s.\n", removed, label, historyNote(historyBytes)); err != nil {
		return err
	}
	return nil
}

// planInstructionHistory uses the same pinned-root reader as instruction
// lookup. The returned approval binds every path to its previewed bytes and
// physical file identity.
func planInstructionHistory(root string, now time.Time) ([]instruction.CapturePruneApproval, error) {
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return nil, err
	}
	delivery, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return nil, err
	}
	defer func() { _ = delivery.Close() }()
	return instruction.PlanCapturePruning(delivery, now)
}

// pruneInstructionHistory rechecks the approved snapshots before removal.
func pruneInstructionHistory(root string, now time.Time, approved []instruction.CapturePruneApproval) ([]string, error) {
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return nil, err
	}
	delivery, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return nil, err
	}
	defer func() { _ = delivery.Close() }()
	return instruction.PruneSelectedCaptures(delivery, now, approved)
}

type launchJournalCleanupReport struct {
	Path             string                    `json:"path"`
	Phase            launch.JournalPhase       `json:"phase"`
	Backend          string                    `json:"backend"`
	Profile          string                    `json:"profile"`
	LaunchNonce      string                    `json:"launch_nonce"`
	CreatedAt        time.Time                 `json:"created_at"`
	KnownResources   []launch.ResourceIdentity `json:"known_resources"`
	ResourceEvidence string                    `json:"resource_evidence"`
}

const launchJournalRelativePath = "meta/launch/journal.json"

func loadLaunchJournalForCleanup(root *fsq.DeliveryRoot) (launch.LaunchJournal, []byte, error) {
	file, info, err := root.OpenRegularNoFollow(launchJournalRelativePath)
	if err != nil {
		return launch.LaunchJournal{}, nil, err
	}
	defer func() { _ = file.Close() }()
	if info.Mode().Perm() != 0o600 {
		return launch.LaunchJournal{}, nil, fmt.Errorf("launch journal permissions are %04o, want 0600", info.Mode().Perm())
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return launch.LaunchJournal{}, nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var record launch.LaunchJournal
	if err := decoder.Decode(&record); err != nil {
		return launch.LaunchJournal{}, nil, fmt.Errorf("decode launch journal: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return launch.LaunchJournal{}, nil, fmt.Errorf("decode launch journal: multiple JSON values")
		}
		return launch.LaunchJournal{}, nil, fmt.Errorf("decode launch journal: %w", err)
	}
	return record, data, nil
}

func cleanupLaunchJournal(root string, jsonOutput, dryRun, yes bool) error {
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return err
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return err
	}
	defer func() { _ = deliveryRoot.Close() }()
	record, raw, err := loadLaunchJournalForCleanup(deliveryRoot)
	if err != nil {
		return err
	}
	report := launchJournalCleanupReport{
		Path: launch.JournalPath(deliveryRoot.Base()), Phase: record.Phase,
		Backend: record.Backend, Profile: record.Profile, LaunchNonce: record.LaunchNonce,
		CreatedAt: record.CreatedAt, KnownResources: []launch.ResourceIdentity{},
		ResourceEvidence: "journal is non-authoritative; backend resources may still exist",
	}
	if record.Binding != nil {
		report.KnownResources = append(report.KnownResources, record.Binding.Resources.Resources...)
	}
	if record.SeatOp != nil {
		if record.SeatOp.OldResource != "" {
			report.KnownResources = append(report.KnownResources, launch.ResourceIdentity{OpaqueID: record.SeatOp.OldResource, Agent: record.SeatOp.Handle})
		}
		if record.SeatOp.NewResource != "" && record.SeatOp.NewResource != record.SeatOp.OldResource {
			report.KnownResources = append(report.KnownResources, launch.ResourceIdentity{OpaqueID: record.SeatOp.NewResource, Agent: record.SeatOp.Handle})
		}
		report.ResourceEvidence = "seat operation journal is non-authoritative; removing it does not close backend resources or restore prior ticket/conversation snapshots"
	}
	if dryRun {
		if jsonOutput {
			return writeJSON(os.Stdout, map[string]any{"removed": false, "launch_journal": report})
		}
		return writeLaunchJournalCleanupReport("Would remove", report)
	}
	if !yes {
		if err := writeLaunchJournalCleanupReport("Will remove", report); err != nil {
			return err
		}
		confirmed, err := confirmPrompt("Remove this recovery journal and leave any backend resources untouched?")
		if err != nil {
			return err
		}
		if !confirmed {
			return writeStdoutLine("Aborted.")
		}
	}
	admission, err := admitZapGate(root)
	if err != nil {
		return err
	}
	defer admission.Release()
	lease, err := launch.AcquireLease(deliveryRoot, record.LaunchNonce, admission)
	if err != nil {
		return err
	}
	defer func() { _ = lease.Release() }()
	if err := launch.ClearJournalRaw(deliveryRoot, lease, raw); err != nil {
		return err
	}
	if jsonOutput {
		return writeJSON(os.Stdout, map[string]any{"removed": true, "launch_journal": report})
	}
	return writeLaunchJournalCleanupReport("Removed", report)
}

func writeLaunchJournalCleanupReport(action string, report launchJournalCleanupReport) error {
	if err := writeStdout("%s launch journal %s\n", action, report.Path); err != nil {
		return err
	}
	if err := writeStdout("Backend: %s; profile: %s; nonce: %s; phase: %s\n", report.Backend, report.Profile, report.LaunchNonce, report.Phase); err != nil {
		return err
	}
	if len(report.KnownResources) == 0 {
		return writeStdoutLine("Known resources: none recorded; live resources may still exist.")
	}
	for _, resource := range report.KnownResources {
		if err := writeStdout("Known resource: %s (agent: %s)\n", resource.OpaqueID, resource.Agent); err != nil {
			return err
		}
	}
	return nil
}

func findIncomingPictureFiles(root string, cutoff time.Time) ([]string, error) {
	dir := fsq.AgentRemoteFiles(root, thread.HumanHandle)
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var matches []string
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasPrefix(entry.Name(), ".incoming-") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			matches = append(matches, filepath.Join(dir, entry.Name()))
		}
	}
	return matches, nil
}

func historyNote(bytes int64) string {
	if bytes == 0 {
		return ""
	}
	return fmt.Sprintf(", %d bytes of mailbox history", bytes)
}

// parseByteSize reads a positive size such as "100MB", "64KB" or "4096B".
func parseByteSize(s string) (int64, error) {
	t := strings.ToUpper(strings.TrimSpace(s))
	shift := 0
	for _, u := range []struct {
		suffix string
		shift  int
	}{{"GB", 30}, {"MB", 20}, {"KB", 10}, {"B", 0}} {
		if num, ok := strings.CutSuffix(t, u.suffix); ok {
			t, shift = strings.TrimSpace(num), u.shift
			break
		}
	}
	n, err := strconv.ParseInt(t, 10, 64)
	if err != nil || n <= 0 || n > (1<<62)>>shift {
		return 0, fmt.Errorf("%q is not a positive size such as 100MB", s)
	}
	return n << shift, nil
}

// historyMessageDirs are the mailbox directories that hold message files:
// unread mail first, then read mail and sent copies.
func historyMessageDirs(root, agent string) []string {
	return []string{fsq.AgentInboxNew(root, agent), fsq.AgentInboxCur(root, agent), fsq.AgentOutboxSent(root, agent)}
}

// findQuarantinedFollowUps returns the follow-up timer files that could not
// be parsed and were set aside, modified before cutoff. An armed timer is
// never a candidate: an overdue one resolves at the next promotion.
func findQuarantinedFollowUps(root string, cutoff time.Time) ([]fsq.HistoryFile, error) {
	agents, err := fsq.ListAgents(root)
	if os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var found []fsq.HistoryFile
	for _, agent := range agents {
		dir := fsq.AgentFollowUps(root, agent)
		entries, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), followup.QuarantineSuffix) {
				continue
			}
			info, err := e.Info()
			if err != nil || !info.ModTime().Before(cutoff) {
				continue
			}
			found = append(found, fsq.HistoryFile{Path: filepath.Join(dir, e.Name()), Agent: agent, Size: info.Size(), Created: info.ModTime()})
		}
	}
	return found, nil
}

// referencedRemoteFiles are the names of the remote files that an unread
// message, or a message whose id open holds (an open obligation and its
// replies), names as [image: <path>].
func referencedRemoteFiles(root string, open map[string]bool) (map[string]bool, error) {
	names := map[string]bool{}
	agents, err := fsq.ListAgents(root)
	if os.IsNotExist(err) {
		return names, nil
	} else if err != nil {
		return nil, err
	}
	for _, agent := range agents {
		for i, dir := range historyMessageDirs(root, agent) {
			entries, err := os.ReadDir(dir)
			if os.IsNotExist(err) {
				continue
			} else if err != nil {
				return nil, err
			}
			for _, e := range entries {
				name := e.Name()
				if !e.Type().IsRegular() || !strings.HasSuffix(name, ".md") || i > 0 && !open[fsq.HistoryID(name)] {
					continue
				}
				msg, err := format.ReadMessageFile(filepath.Join(dir, name))
				if err != nil {
					continue // kept as unparsable; it names nothing readable
				}
				for _, ref := range picture.DisplayReferences(msg.Body) {
					names[ref.Name] = true
				}
			}
		}
	}
	if err := referencedDLQFiles(root, names); err != nil {
		return nil, err
	}
	return names, nil
}

func referencedDLQFiles(root string, names map[string]bool) error {
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return err
	}
	delivery, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return err
	}
	defer func() { _ = delivery.Close() }()
	agents, err := fsq.ListAgents(root)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, agent := range agents {
		for _, box := range []string{"new", "cur"} {
			dir := filepath.Join(fsq.AgentBase(root, agent), "dlq", box)
			entries, err := os.ReadDir(dir)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".md") {
					continue
				}
				envelope, body, err := fsq.ReadDLQEnvelope(delivery, filepath.Join("agents", agent, "dlq", box, entry.Name()))
				if err != nil {
					return fmt.Errorf("cannot read dead letter %s while retaining pictures: %w; run %s to inspect it or %s to purge it before cleanup", filepath.Join(dir, entry.Name()), err, dlqRemedy(delivery.Base(), agent, "list"), dlqRemedy(delivery.Base(), agent, "purge"))
				}
				if envelope.RetryState == fsq.RetryStateDelivered || envelope.RetryDelivered {
					continue
				}
				for _, ref := range picture.DisplayReferences(string(body)) {
					names[ref.Name] = true
				}
			}
		}
	}
	return nil
}

// keepClosersOfKeptOpeners removes from candidates every message, with its
// receipts, on the path that closed an obligation (closers maps it to the
// openers of those obligations) when one of those openers keeps a copy
// outside candidates, so an answered opener never stays without the path to
// its answer. It keeps one path per closed obligation and nothing below it.
func keepClosersOfKeptOpeners(root string, candidates []fsq.HistoryFile, closers map[string][]string, ids map[string]string) ([]fsq.HistoryFile, error) {
	removing := map[string]bool{}
	for _, c := range candidates {
		removing[c.Path] = true
	}
	openers := map[string]bool{}
	for _, ids := range closers {
		for _, opener := range ids {
			openers[opener] = true
		}
	}
	keptCopy := map[string]bool{}
	agents, err := fsq.ListAgents(root)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, agent := range agents {
		for _, dir := range historyMessageDirs(root, agent) {
			entries, err := os.ReadDir(dir)
			if os.IsNotExist(err) {
				continue
			} else if err != nil {
				return nil, err
			}
			for _, e := range entries {
				id := historyID(filepath.Join(dir, e.Name()), ids)
				if openers[id] && e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".md") && !removing[filepath.Join(dir, e.Name())] {
					keptCopy[id] = true
				}
			}
		}
	}
	out := candidates[:0]
	for _, c := range candidates {
		if !slices.ContainsFunc(closers[fsq.HistoryID(filepath.Base(c.Path))], func(opener string) bool { return keptCopy[opener] }) {
			out = append(out, c)
		}
	}
	return out, nil
}
