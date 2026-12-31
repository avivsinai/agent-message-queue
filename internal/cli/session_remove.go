package cli

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/followup"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const (
	sessionRemoveSchema = "amq/session-remove/v1"
	// sessionArchiveTime names one archive of a session: its time in UTC.
	sessionArchiveTime = "20060102T150405.000000000Z"
)

var beforeSessionRemoveArchive = func() {}
var afterSessionRemoveRename = func() {}
var beforeSessionRemoveRecheck = func() {}

type sessionRemoveSeat struct {
	Handle           string `json:"handle"`
	State            string `json:"state"`
	Evidence         string `json:"evidence"`
	WakeState        string `json:"wake_state,omitempty"`
	NeedConfirmation bool   `json:"need_confirmation,omitempty"`
	OwnerConfirmed   bool   `json:"owner_confirmed,omitempty"`
}

type sessionRemoveMail struct {
	ID   string `json:"id"`
	From string `json:"from"`
	To   string `json:"to"`
}

func (m sessionRemoveMail) String() string { return m.ID + " from " + m.From + " to " + m.To }

type sessionRemoveResult struct {
	Schema           string                  `json:"schema"`
	Session          string                  `json:"session"`
	Outcome          string                  `json:"outcome"`
	Reason           string                  `json:"reason,omitempty"`
	BlockedSeat      string                  `json:"blocked_seat,omitempty"`
	DryRun           bool                    `json:"dry_run"`
	Seats            []sessionRemoveSeat     `json:"seats"`
	Withdrawals      []threadSettleEntryJSON `json:"withdrawals"`
	ArchivePath      string                  `json:"archive_path,omitempty"`
	TeamRecord       string                  `json:"team_record"`
	UserUnread       int                     `json:"user_unread"`
	LateUnread       int                     `json:"late_unread,omitempty"`
	LateOpenRequests int                     `json:"late_open_requests,omitempty"`
	LateMail         []sessionRemoveMail     `json:"late_mail,omitempty"`
	DeadLetters      int                     `json:"dead_letters"`
	ArmedFollowUps   int                     `json:"armed_follow_ups"`
	ExitCode         int                     `json:"exit_code"`
	Remedy           string                  `json:"remedy,omitempty"`
	archived         bool
}

type sessionRemoveRefusal struct {
	code                 int
	reason, remedy, seat string
}

func (e *sessionRemoveRefusal) Error() string { return e.remedy }
func seatErr(err error, h string) error       { r := err.(*sessionRemoveRefusal); r.seat = h; return r }

func sessionRemoveRefuse(code int, reason, format string, args ...any) error {
	return &sessionRemoveRefusal{code: code, reason: reason, remedy: fmt.Sprintf(format, args...)}
}

// sessionRemoveUnreadRemedy names the roots, because the caller can select the
// base with --root from any folder.
func sessionRemoveUnreadRemedy(root, base, handle, name string) string {
	return fmt.Sprintf("Run %s before you run %s again.", wakeDrainRemedy(root, handle), sessionRemoveCommand(base, name))
}

// sessionRemoveCommand names the base root: another project can have a session
// of the same name. Let no punctuation touch it in a text.
func sessionRemoveCommand(base, name string, flags ...string) wakeRemedyArgv {
	return append(newWakeRemedy("amq", "session", "remove", "--root", base, name), flags...)
}

type sessionRemoveRequestPlan struct {
	owners []string
	count  int
}

func runSessionRemove(args []string) error {
	fs := flag.NewFlagSet("session remove", flag.ContinueOnError)
	common := addCommonFlags(fs)
	dryRun := fs.Bool("dry-run", false, "Inspect without withdrawing requests or archiving")
	confirmExited := fs.String("confirm-exited", "", "Comma-separated unknown seats the owner confirms exited (no 'all')")
	usage := usageWithFlags(fs, "amq session remove <name> [--dry-run] [--confirm-exited HANDLES] [--json]",
		"Withdraw local requests, archive a finished coop session, and close its team record.",
		"Run from an unpinned owner terminal. Every live seat must be exited in its terminal first. Managed layouts use amq launch close. No mail is deleted; amq session restore brings the session back.")
	name, flagArgs, peelErr := peelSessionCreateName(fs, args)
	if peelErr != nil {
		flagArgs = args
	}
	if handled, err := parseFlagsAllowPositionals(fs, flagArgs, usage); handled || err != nil {
		return err
	}
	if peelErr != nil || fs.NArg() != 0 || strings.TrimSpace(name) == "" {
		return UsageError("amq session remove requires exactly one session name; usage: amq session remove feature-x")
	}
	result := sessionRemoveResult{
		Schema: sessionRemoveSchema, Session: name, Outcome: "action_required", DryRun: *dryRun,
		Seats: []sessionRemoveSeat{}, Withdrawals: []threadSettleEntryJSON{}, TeamRecord: "absent",
	}
	err := runSessionRemoveOperation(&result, common, name, *confirmExited)
	if err != nil {
		refusal := sessionRefusal(err)
		result.ExitCode, result.Reason, result.Remedy = refusal.code, refusal.reason, refusal.remedy
		result.BlockedSeat = refusal.seat
		if result.archived {
			result.Outcome = "archived"
		}
		return reportSessionRefusal(common.JSON, result, refusal.code, err)
	}
	result.ExitCode = ExitSuccess
	if common.JSON {
		return writeJSON(os.Stdout, result)
	}
	exited, neverStarted, confirmed, need := 0, 0, 0, []string{}
	for _, seat := range result.Seats {
		switch {
		case seat.OwnerConfirmed:
			confirmed++
		case seat.NeedConfirmation:
			need = append(need, seat.Handle)
		case seat.State == "exited":
			exited++
		case seat.State == "never_started":
			neverStarted++
		}
	}
	verb, withdrew := "Removed", "withdrew"
	if result.DryRun {
		verb, withdrew = "Would remove", "would withdraw"
	}
	requestCount := 0
	for _, withdrawal := range result.Withdrawals {
		requestCount += withdrawal.Count
	}
	return writeStdout("%s session %q: %d exited, %d never started, %d owner-confirmed, %d need confirmation [%s]; %s %d requests in %d groups; user unread %d; dead letters %d; armed follow-ups %d; archive %s; team record %s.\n",
		verb, name, exited, neverStarted, confirmed, len(need), strings.Join(need, ","), withdrew, requestCount, len(result.Withdrawals), result.UserUnread, result.DeadLetters, result.ArmedFollowUps, result.ArchivePath, result.TeamRecord)
}

// sessionRefusal gives each error of a removal or a restore its reason.
func sessionRefusal(err error) *sessionRemoveRefusal {
	var refusal *sessionRemoveRefusal
	if errors.As(err, &refusal) {
		return refusal
	}
	code := GetExitCode(err)
	reason := map[int]string{ExitUsage: "invalid_invocation", ExitNotFound: "session_not_found", ExitContextMismatch: "context_mismatch", ExitActionRequired: "action_required"}[code]
	if reason == "" {
		reason = "local_error"
	}
	return &sessionRemoveRefusal{code: code, reason: reason, remedy: err.Error()}
}

func reportSessionRefusal(asJSON bool, result any, code int, err error) error {
	if asJSON {
		if writeErr := writeJSON(os.Stdout, result); writeErr != nil {
			return errors.Join(err, writeErr)
		}
	}
	if GetExitCode(err) == code {
		return err
	}
	return WithExitCode(code, err)
}

func runSessionRemoveOperation(result *sessionRemoveResult, common *commonFlags, name, confirmExited string) error {
	return withSessionArchiveBase("remove", common, name, result.DryRun, func(baseRoot *fsq.DeliveryRoot, base string) error {
		return runSessionRemoveAtBase(result, baseRoot, base, name, confirmExited)
	})
}

// withSessionArchiveBase runs a removal or a restore at the base root. Only an
// unpinned owner terminal passes, and both commands take one lock per session.
func withSessionArchiveBase(verb string, common *commonFlags, name string, dryRun bool, operation func(*fsq.DeliveryRoot, string) error) error {
	if runtime.GOOS == "windows" {
		return sessionRemoveRefuse(ExitUsage, "unsupported_platform", "amq session %s is not supported on native Windows. Run it in WSL.", verb)
	}
	if err := validateSessionName(name); err != nil {
		return UsageError("invalid session: %v", err)
	}
	base, err := sessionBaseRoot(common.Root)
	if err != nil {
		return err
	}
	if common.Me != "" && common.Me != reservedHumanHandle {
		return ContextMismatchError("amq session %s: only an unpinned owner terminal may %s a session", verb, verb)
	}
	if err := guardOwnerProofWrite(base, reservedHumanHandle); err != nil {
		return err
	}
	baseIdentity, err := fsq.SnapshotDeliveryRoot(base)
	if err != nil {
		return err
	}
	baseRoot, err := fsq.OpenDeliveryRoot(base, baseIdentity)
	if err != nil {
		return err
	}
	defer func() { _ = baseRoot.Close() }()
	if dryRun {
		return operation(baseRoot, base)
	}
	lockFile, err := baseRoot.OpenLockFile(filepath.Join("meta", "session-remove"), name+".lock", 0o600)
	if err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "remove_lock_unavailable", "Lock session %q to %s it: %v", name, verb, err)
	}
	defer func() { _ = lockFile.Close() }()
	return fsq.WithExclusiveFileLock(lockFile, func() error { return operation(baseRoot, base) })
}

func runSessionRemoveAtBase(result *sessionRemoveResult, baseRoot *fsq.DeliveryRoot, base, name, confirmExited string) (err error) {
	child, err := baseRoot.OpenDirectChild(name)
	if errors.Is(err, os.ErrNotExist) {
		return recoverSessionRemove(result, baseRoot, base, name)
	}
	if err != nil {
		return ContextMismatchError("session %q is not a stable direct child of the base: %v", name, err)
	}
	defer func() { _ = child.Close() }()
	if err := routeValidateRemovedSession(child.Base()); err != nil {
		return err
	}
	userUnread, err := sessionRemoveUnread(child.Base(), reservedHumanHandle, name)
	result.UserUnread = len(userUnread)
	if err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "mailbox_unverified", "Read the user inbox before removal: %v", err)
	}
	declaration, err := team.ReadRecord(base, name)
	if err == nil {
		result.TeamRecord = declaration.State
	} else if !errors.Is(err, fs.ErrNotExist) {
		return sessionRemoveRefuse(ExitActionRequired, "team_record_unreadable", "Read the team record for session %q before removal: %v", name, err)
	}
	result.DeadLetters, result.ArmedFollowUps, err = countSessionRemoveRetained(child)
	if err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "retained_state_unverified", "Count retained state for session %q: %v", name, err)
	}
	requestPlan, requestRoots, err := planSessionRemoveLifecycle(result, child, base, name, confirmExited)
	if err != nil {
		return err
	}
	admission, err := admitZapGate(base)
	if err != nil {
		return err
	}
	defer admission.Release()
	result.ArchivePath = filepath.Join(base, "meta", "session-archive", name, time.Now().UTC().Format(sessionArchiveTime))
	archiveParent, err := prepareSessionRemoveArchiveParent(baseRoot, child, name, result.DryRun)
	if err != nil {
		return err
	}
	if archiveParent != nil {
		defer func() { _ = archiveParent.Close() }()
	}
	defer func() {
		var refusal *sessionRemoveRefusal
		if errors.As(err, &refusal) && !result.archived && slices.ContainsFunc(result.Withdrawals, func(w threadSettleEntryJSON) bool { return w.MessageID != "" }) {
			refusal.remedy = "The published withdrawals stay; a retry does not publish them again. " + refusal.remedy // a remedy can end with a command
		}
	}()
	if err := withdrawSessionRemoveRequests(result, child.Base(), base, name, requestPlan, requestRoots); err != nil {
		return err
	}
	if result.DryRun {
		result.Outcome = "would_remove"
		if declaration.State == "open" {
			result.TeamRecord = "would_close"
		}
		return nil
	}
	for _, handle := range listSessionAgents(child.Base()) {
		if handle == reservedHumanHandle {
			continue
		}
		unread, err := sessionRemoveUnread(child.Base(), handle, name)
		if err != nil {
			return sessionRemoveRefuse(ExitActionRequired, "mailbox_unverified", "Recheck seat %s before archive: %v", handle, err)
		}
		if len(unread) != 0 {
			return seatErr(sessionRemoveRefuse(ExitActionRequired, "seat_unread_mail", "Seat %s received %d messages during removal; the queue is not archived. %s", handle, len(unread), sessionRemoveUnreadRemedy(child.Base(), base, handle, name)), handle)
		}
	}
	beforeSessionRemoveRecheck()
	requestPlan, _, err = planSessionRemoveLifecycle(result, child, base, name, confirmExited)
	if err != nil {
		return err
	}
	if requestPlan.count != 0 {
		return sessionRemoveRefuse(ExitActionRequired, "session_changed", "Session %q gained a request during removal. Withdraw it, then run %s again.", name, sessionRemoveCommand(base, name))
	}
	if err := child.VerifyBase(); err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "session_changed", "Session %q changed before archive: %v", name, err)
	}
	if archiveParent == nil {
		return sessionRemoveRefuse(ExitActionRequired, "archive_parent_unavailable", "Session %q has no verified archive parent.", name)
	}
	if err := archiveParent.VerifyBase(); err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "session_changed", "Archive parent for session %q changed before rename: %v", name, err)
	}
	archiveRel, err := filepath.Rel(base, result.ArchivePath)
	if err != nil {
		return err
	}
	if err := child.Close(); err != nil {
		return err
	}
	beforeSessionRemoveArchive()
	if err := baseRoot.RenameNoReplace(name, archiveRel); err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "archive_failed", "Session %q was not archived: %v", name, err)
	}
	result.archived = true
	result.Outcome = "archived"
	afterSessionRemoveRename()
	if err := baseRoot.SyncDirChain(filepath.Dir(archiveRel)); err != nil {
		remedy := fmt.Sprintf("Session %q is archived at %s, but directory sync failed: %v", name, result.ArchivePath, err)
		if declaration.State == "open" {
			remedy += " " + closeTeamRecordRemedy(base, declaration) + "."
		}
		return sessionRemoveRefuse(ExitActionRequired, "archive_sync_failed", "%s", remedy)
	}
	if declaration.State == "open" {
		if _, err := team.CloseRemovedRecord(base, name); err != nil {
			return sessionRemoveRefuse(ExitActionRequired, "team_record_close_failed", "Session %q is archived at %s. %s. (%v)", name, result.ArchivePath, closeTeamRecordRemedy(base, declaration), err)
		}
		result.TeamRecord = "closed"
	}
	requestRoots, err = thread.SessionRoots(base)
	if err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "archive_recheck_failed", "List siblings after archiving session %q: %v", name, err)
	}
	requestRoots = append(requestRoots, thread.ScanRoot{Session: name, Root: result.ArchivePath})
	late, lateOpen, err := scanSessionRemoveArchive(result.ArchivePath, name, userUnread, requestRoots)
	if err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "archive_recheck_failed", "Session %q is archived at %s, but its final activity scan failed: %v", name, result.ArchivePath, err)
	}
	result.LateMail, result.LateUnread, result.LateOpenRequests = late, len(late), lateOpen
	if len(late) != 0 || lateOpen != 0 {
		return sessionRemoveRefuse(ExitActionRequired, "late_delivery", "Session %q is archived at %s with %d new unread messages %q and %d open requests. Inspect the archive and settle or route that activity manually.", name, result.ArchivePath, len(late), late, lateOpen)
	}
	result.Outcome = "removed"
	return nil
}

func routeValidateRemovedSession(root string) error {
	item, skipped, skip := classifySessionChild(filepath.Dir(root), filepath.Base(root))
	if skip {
		return ContextMismatchError("session root %s is not removable: %s", root, skipped.Reason)
	}
	if item.Kind != sessionKindCanonical {
		return UsageError("session removal requires a canonical session name")
	}
	return nil
}

func sessionRemoveManagedLayoutGuard(root *fsq.DeliveryRoot, name string) error {
	if _, err := launch.LoadBinding(root); err == nil {
		return sessionRemoveRefuse(ExitActionRequired, "managed_layout", "Session %q has a managed layout. Run %s and then retry.", name, newWakeRemedy("amq", "launch", "close", "--root", root.Base(), "--stop"))
	} else if !errors.Is(err, os.ErrNotExist) {
		return sessionRemoveRefuse(ExitActionRequired, "launch_state_unresolved", "Inspect the managed launch binding for session %q: %v", name, err)
	}
	if _, err := launch.LoadJournal(root); err == nil {
		return sessionRemoveRefuse(ExitActionRequired, "managed_layout", "Session %q has a managed launch journal. Run %s and then retry.", name, newWakeRemedy("amq", "launch", "close", "--root", root.Base(), "--stop"))
	} else if !errors.Is(err, os.ErrNotExist) {
		return sessionRemoveRefuse(ExitActionRequired, "launch_state_unresolved", "Inspect the managed launch journal for session %q: %v", name, err)
	}
	return nil
}

func planSessionRemoveRequestsAcross(roots []thread.ScanRoot, base, name string) (sessionRemoveRequestPlan, error) {
	scan, reduced, err := thread.ScanObligations(roots, time.Time{}, func(path string, err error) error {
		return fmt.Errorf("read request evidence %s: %w", path, err)
	})
	if err != nil {
		return sessionRemoveRequestPlan{}, sessionRemoveRefuse(ExitActionRequired, "requests_unverified", "Read requests for session %q: %v", name, err)
	}
	if err := sessionRemoveUndecidedHistory(roots, scan, reduced, name); err != nil {
		return sessionRemoveRequestPlan{}, sessionRemoveRefuse(ExitActionRequired, "requests_unverified", "Session %q has request history that cannot be decided: %v. Restore the missing message when a session archive holds it, or move that file out of the queue when it needs no more work, then run %s again.", name, err, sessionRemoveCommand(base, name))
	}
	for _, routed := range reduced.OutboundOpeners {
		if routed.Session == name && !routed.Closed {
			return sessionRemoveRequestPlan{}, sessionRemoveRefuse(ExitActionRequired, "cross_session_request", "Session %q has request %s to a receiver in another project or in a removed session. AMQ cannot read there whether it is closed. Removal works after its answer arrives in session %s.", name, routed.ID, name)
		}
	}
	owners := map[string]bool{}
	plan := sessionRemoveRequestPlan{}
	for _, obligation := range reduced.Obligations {
		if !obligation.Open() {
			continue
		}
		localRequester := obligation.Requester.Project == "" && obligation.Requester.Session == name
		localOwner := obligation.Owner.Project == "" && obligation.Owner.Session == name
		if localRequester != localOwner {
			route := ""
			if i := slices.IndexFunc(roots, func(r thread.ScanRoot) bool { return r.Session == obligation.Owner.Session }); obligation.Owner.Project == "" && i >= 0 {
				route = " --root " + shellQuoteArg(roots[i].Root) + " --me " + obligation.Owner.Handle
			}
			return sessionRemoveRequestPlan{}, sessionRemoveRefuse(ExitActionRequired, "cross_session_request", "Session %q has cross-session request %s. Close it with: %s", name, obligation.Opener.ID, closeReplyCommand(route, obligation.Opener.ID, obligation.Opener.Kind))
		}
		if localRequester && localOwner {
			item, ok, parseErr := format.ParseTaskRef(obligation.Opener.Context)
			if parseErr == nil && ok && obligation.Opener.ContextError == "" && obligation.Opener.Thread == format.DispatchThreadID(item) {
				route := ""
				if i := slices.IndexFunc(roots, func(r thread.ScanRoot) bool { return r.Session == name }); i >= 0 {
					route = " --root " + shellQuoteArg(roots[i].Root)
				}
				return sessionRemoveRequestPlan{}, sessionRemoveRefuse(ExitActionRequired, "open_dispatch", "Finish dispatch %s with: amq dispatch finish %s%s --me %s --disposition withdrawn --reason 'session %s removed'", item, item, route, obligation.Requester.Handle, name)
			}
			owners[obligation.Owner.Handle] = true
			plan.count++
		}
	}
	plan.owners = slices.Sorted(maps.Keys(owners))
	return plan, nil
}

type sessionRemoveSeatEvidence struct {
	used, exited, live, unverified          bool
	exitEvidence, liveEvidence, badEvidence string
}

// process records a holder's state. An exited holder proves the seat exited
// only when provesExit; otherwise the seat stays used without exit proof.
func (e *sessionRemoveSeatEvidence) process(holder launch.HolderIdentity, evidence string, provesExit bool) {
	e.used = true
	switch state, _ := launch.InspectHolder(holder); state {
	case launch.LeaseStale:
		if provesExit {
			e.exited, e.exitEvidence = true, evidence
		}
	case launch.LeaseValid:
		e.live, e.liveEvidence = true, evidence
	default:
		e.unverified, e.badEvidence = true, evidence+"_unverified"
	}
}

// sessionRemoveRecordRemedy is the next step for a harness record that cannot
// be read. The stores hold the records of every project on this computer.
const sessionRemoveRecordRemedy = "The record can belong to any project on this computer. Inspect it first: a record from a newer amq needs an amq upgrade. If no running session uses it, repair or move it, then retry."

func planSessionRemoveSeats(root, base, name string) ([]sessionRemoveSeat, error) {
	scope := inventoryDeliveryRoot(root, base)
	if scope.Err != nil || len(scope.Skipped) != 0 {
		return nil, sessionRemoveRefuse(ExitActionRequired, "mailbox_unverified", "Inspect every mailbox in session %q before removal.", name)
	}
	rootID, err := resolveTreeIdentityToken(root)
	if err != nil {
		return nil, sessionRemoveRefuse(ExitActionRequired, "runtime_unverified", "Read the tree identity of session %q: %v", name, err)
	}
	entries, err := harnessidentity.ExecListStrict()
	if err != nil {
		return nil, sessionRemoveRefuse(ExitActionRequired, "runtime_unverified", "Read coop process identities for session %q: %v. %s", name, err, sessionRemoveRecordRemedy)
	}
	records := map[string][]harnessidentity.ExecEntry{}
	for _, entry := range entries {
		if fsq.SamePersistedTreeIdentity(rootID, entry.Record.RootID) {
			records[entry.Record.Me] = append(records[entry.Record.Me], entry)
		}
	}
	targets := []sessionRemoveSeat{}
	for _, agent := range scope.Agents {
		if agent.Handle == reservedHumanHandle {
			continue
		}
		handle := agent.Handle
		if len(agent.MailboxIssues) != 0 {
			return nil, seatErr(sessionRemoveRefuse(ExitActionRequired, "mailbox_unverified", "Seat %s has an unreadable mailbox. Inspect it, then retry.", handle), handle)
		}
		unread, err := sessionRemoveUnread(root, handle, name)
		if err != nil {
			return nil, seatErr(sessionRemoveRefuse(ExitActionRequired, "mailbox_unverified", "Seat %s has unreadable inbox state: %v", handle, err), handle)
		}
		if len(unread) != 0 {
			return nil, seatErr(sessionRemoveRefuse(ExitActionRequired, "seat_unread_mail", "Seat %s has %d unread messages. %s", handle, len(unread), sessionRemoveUnreadRemedy(root, base, handle, name)), handle)
		}
		target := sessionRemoveSeat{Handle: handle, WakeState: "none"}
		var evidence sessionRemoveSeatEvidence
		if agent.PresenceErr != nil {
			evidence.unverified, evidence.badEvidence = true, "presence_unreadable"
		}
		if agent.Presence != nil {
			evidence.used = true
			if agent.Presence.HookActivity != nil && sessionRemovePresenceLive(agent.Presence, time.Now()) {
				evidence.live, evidence.liveEvidence = true, "presence"
			}
		}
		// Every coop exec writes identity.json before its exec record, and only
		// Claude, Codex and agy write an exec record. A newer identity or another
		// harness belongs to a later start, so the old record proves no exit.
		// SHORTCUT: RecordedAt is the record's file time, which a coarse kernel
		// clock or a filesystem with 1 s times can date before the identity
		// written just ahead of it. So a same-harness exit and restart within 1 s
		// of the record write reads as exited until the new start writes its own
		// exec record; the harness check still catches another harness. A write
		// time stored inside the exec record would remove this allowance.
		identity, identityErr := agentidentity.Read(root, handle)
		evidence.used = evidence.used || !errors.Is(identityErr, fs.ErrNotExist)
		observed, observedErr := time.Parse(time.RFC3339Nano, identity.ObservedAt)
		for _, entry := range records[handle] {
			record := entry.Record
			proves := errors.Is(identityErr, fs.ErrNotExist) ||
				(identityErr == nil && observedErr == nil && identity.Harness == record.Harness && !observed.After(entry.RecordedAt.Add(time.Second)))
			evidence.process(record.Holder, "exec_record", proves)
			if launch.RunsUnderProcess(record.Holder) {
				return nil, sessionRemoveRefuse(ExitContextMismatch, "caller_in_target_session", "Run %s from outside seat %s.", sessionRemoveCommand(base, name), handle)
			}
		}
		wake := inspectWakeLock(root, handle)
		wakeLive := wake.Exists && wake.Status == wakeLockValid && !wakeLockStaleFromProcessExamination(wake)
		if wake.Exists {
			evidence.used, target.WakeState = true, "stale"
		}
		if wakeLive {
			target.WakeState = "live"
		}
		wakeHolder, hasWakeHolder, wakeErr := sessionRemoveWakeHolder(wake)
		if wakeErr != nil {
			evidence.unverified, evidence.badEvidence = true, "wake_unverified"
		} else if hasWakeHolder {
			evidence.process(wakeHolder, "wake_process", errors.Is(identityErr, fs.ErrNotExist))
		} else if wakeLive {
			evidence.live, evidence.liveEvidence = true, "wake"
		}
		bridge := inspectWakePiBridgeLiveness(root, handle, time.Now())
		switch bridge.State {
		case piBridgeLivenessAbsent:
		case piBridgeLivenessLive, piBridgeLivenessNotReady:
			evidence.used, evidence.live, evidence.liveEvidence = true, true, "pi_bridge_"+string(bridge.State)
		case piBridgeLivenessStale, piBridgeLivenessShutdown:
			evidence.used = true
		default:
			evidence.used, evidence.unverified, evidence.badEvidence = true, true, "pi_bridge_"+string(bridge.State)
		}
		claude, claudeErr := harnessidentity.ClaudeHolders(rootID, handle)
		codex, codexErr := harnessidentity.CodexHolders(rootID, handle)
		if err := errors.Join(claudeErr, codexErr); err != nil {
			return nil, sessionRemoveRefuse(ExitActionRequired, "join_unverified", "Read coop join records for session %q: %v. %s", name, err, sessionRemoveRecordRemedy)
		}
		evidence.used = evidence.used || len(claude)+len(codex) != 0
		if live, err := sessionRemoveJoinRuns(claude, codex); err != nil {
			evidence.unverified, evidence.badEvidence = true, "join_unverified"
		} else if live != "" {
			evidence.live, evidence.liveEvidence = true, live
		}
		if evidence.exited && evidence.liveEvidence == "presence" {
			evidence.live = false
		}
		used, err := sessionRemoveSeatUsed(root, handle)
		if err != nil {
			evidence.unverified, evidence.badEvidence = true, "mail_history_unverified"
		}
		evidence.used = evidence.used || used
		switch {
		case evidence.unverified:
			target.State, target.Evidence = "live", evidence.badEvidence
		case evidence.live:
			target.State, target.Evidence = "live", evidence.liveEvidence
		case evidence.exited:
			target.State, target.Evidence = "exited", evidence.exitEvidence
		case !evidence.used:
			target.State, target.Evidence = "never_started", "no_process_or_mail_record"
		default:
			target.State, target.Evidence = "unknown", "used_without_exit_proof"
		}
		targets = append(targets, target)
	}
	return targets, nil
}

func sessionRemoveSeatUsed(root, handle string) (bool, error) {
	for _, dir := range []string{fsq.AgentInboxCur(root, handle), fsq.AgentOutboxSent(root, handle), fsq.AgentReceipts(root, handle), filepath.Join(fsq.AgentBase(root, handle), "receipts-pending")} {
		entries, err := os.ReadDir(dir)
		if err == nil && len(entries) != 0 {
			return true, nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}

func checkSessionRemoveSeatConfirmation(result *sessionRemoveResult, raw, base, name string) error {
	confirmed := map[string]bool{}
	if raw != "" {
		for _, handle := range strings.Split(raw, ",") {
			handle = strings.TrimSpace(handle)
			if handle == "" || handle == "all" || fsq.ValidateHandle(handle) != nil {
				return UsageError("--confirm-exited requires a comma-separated list of seat names, not %q", handle)
			}
			confirmed[handle] = true
		}
	}
	missing := []string{}
	var blocked error // the first live seat or stale confirmation, refused after every unknown seat is marked
	for i := range result.Seats {
		seat := &result.Seats[i]
		if seat.State == "live" {
			if blocked == nil {
				blocked = seatErr(sessionRemoveRefuse(ExitActionRequired, "seat_live", "Seat %s is live (%s). Exit it in its terminal, then run %s again.", seat.Handle, seat.Evidence, sessionRemoveCommand(base, name)), seat.Handle)
			}
			continue
		}
		if confirmed[seat.Handle] {
			if seat.State != "unknown" {
				if blocked == nil {
					blocked = seatErr(sessionRemoveRefuse(ExitActionRequired, "session_changed", "Seat %s is %s, not unknown; owner confirmation is no longer valid. Run %s again without it.", seat.Handle, seat.State, sessionRemoveCommand(base, name)), seat.Handle)
				}
				continue
			}
			seat.OwnerConfirmed = true
		}
		if seat.State == "unknown" && !seat.OwnerConfirmed {
			seat.NeedConfirmation = true
			missing = append(missing, seat.Handle)
		}
	}
	if blocked != nil {
		return blocked
	}
	if len(missing) != 0 && !result.DryRun {
		return seatErr(sessionRemoveRefuse(ExitActionRequired, "seat_exit_unconfirmed", "Seat exit is unproven. Confirm the named seats with: %s", sessionRemoveCommand(base, name, "--confirm-exited", strings.Join(missing, ","))), missing[0])
	}
	return nil
}

func sessionRemovePresenceLive(p *presence.Presence, now time.Time) bool {
	if p.HookActivity.State != "running" && !p.HookActivity.BackgroundActive {
		return false
	}
	observedAt, err := time.Parse(time.RFC3339Nano, p.HookActivity.ObservedAt)
	return err != nil || now.Sub(observedAt) < boardcontract.DefaultLivenessWindow
}

func scanSessionRemoveArchive(root, name string, before []sessionRemoveMail, requestRoots []thread.ScanRoot) ([]sessionRemoveMail, int, error) {
	var late []sessionRemoveMail
	for _, handle := range listSessionAgents(root) {
		unread, err := sessionRemoveUnread(root, handle, name)
		if err != nil {
			return nil, 0, fmt.Errorf("read %s inbox: %w", handle, err)
		}
		for _, mail := range unread {
			if !slices.Contains(before, mail) {
				late = append(late, mail)
			}
		}
	}
	scan, reduced, err := thread.ScanObligations(requestRoots, time.Time{}, func(path string, err error) error {
		return fmt.Errorf("read request evidence %s: %w", path, err)
	})
	if err != nil {
		return nil, 0, err
	}
	if err := sessionRemoveUndecidedHistory(requestRoots, scan, reduced, name); err != nil {
		return nil, 0, err
	}
	lateOpen := 0
	for _, routed := range reduced.OutboundOpeners {
		if routed.Session == name && !routed.Closed {
			lateOpen++
		}
	}
	local := func(p thread.Participant) bool { return p.Project == "" && p.Session == name }
	for _, obligation := range reduced.Obligations {
		if obligation.Open() && (local(obligation.Requester) || local(obligation.Owner)) {
			lateOpen++
		}
	}
	return late, lateOpen, nil
}

// sessionRemoveUndecidedHistory names the first message whose effect on the
// requests of session name cannot be decided: a header that cannot be
// reduced, a lineage that reaches no root in a message that can open a
// request, or an ambiguous effect. Only a message that session name holds a
// copy of, or whose reply address names it, can concern the session.
func sessionRemoveUndecidedHistory(roots []thread.ScanRoot, scan thread.ScanResult, reduced *thread.Reduction, name string) error {
	if len(reduced.Skipped)+len(reduced.Unresolved)+len(reduced.Ambiguous) == 0 {
		return nil
	}
	byKey := make(map[string]*thread.Entry, 2*len(scan.Entries)) // message ID and first path
	for i := range scan.Entries {
		e := &scan.Entries[i]
		byKey[e.ID], byKey[e.Occurrences[0].Path] = e, e
	}
	file := func(e *thread.Entry) string { // its copy in session name, else its first copy
		if e == nil {
			return ""
		}
		o := e.Occurrences[max(0, slices.IndexFunc(e.Occurrences, func(o thread.Occurrence) bool { return o.Session == name }))]
		if i := slices.IndexFunc(roots, func(r thread.ScanRoot) bool { return r.Session == o.Session }); i >= 0 {
			return ", file " + o.Path + ". Run " + newWakeRemedy("amq", "thread", "open", "--root", roots[i].Root, "--max-age", "0").String() + " to inspect it"
		}
		return ", file " + o.Path
	}
	concerns := func(e *thread.Entry) bool {
		_, session, _ := strings.Cut(e.ReplyTo, "@")
		return e.ReplyProject == "" && session == name || slices.ContainsFunc(e.Occurrences, func(o thread.Occurrence) bool { return o.Session == name })
	}
	for _, s := range reduced.Skipped {
		if e := byKey[s.Path]; e == nil || concerns(e) {
			return fmt.Errorf("message file %s cannot be reduced: %s", s.Path, s.Error)
		}
	}
	for _, u := range reduced.Unresolved {
		if e := byKey[u.ID]; e == nil || concerns(e) && thread.OpensObligation(e.Kind, e.Labels) {
			return fmt.Errorf("message %s in session %q refers to %s (%s)%s", u.ID, u.Session, u.MissingRef, u.Reason, file(e))
		}
	}
	for _, a := range reduced.Ambiguous {
		if e := byKey[a.ID]; e == nil || concerns(e) {
			return fmt.Errorf("message %s in session %q has an ambiguous effect: %s%s", a.ID, a.Session, a.Reason, file(e))
		}
	}
	return nil
}

func sessionRemoveWithdrawalReason(name string) string {
	return fmt.Sprintf("removal of session %s started", name)
}

func sessionRemoveUnread(root, handle, name string) ([]sessionRemoveMail, error) {
	dir := fsq.AgentInboxNew(root, handle)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var unread []sessionRemoveMail
	for _, entry := range entries {
		if !opsMessageEntry(entry) {
			continue
		}
		header, err := format.ReadHeaderFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		message := thread.EntryFromHeader(header)
		message.Occurrences = []thread.Occurrence{{Session: name, Agent: handle, Dir: fsq.MailboxInboxNew}}
		withdrawal, ownWithdrawal := thread.OwnerWithdrawalFrom(&message)
		recipient := false
		for _, to := range header.To {
			recipient = recipient || to == handle
		}
		if ownWithdrawal && recipient && withdrawal.Reason == sessionRemoveWithdrawalReason(name) &&
			header.Notify == format.NotifyPassive && header.Priority == format.PriorityLow && strings.TrimSuffix(entry.Name(), ".md") == header.ID {
			continue
		}
		unread = append(unread, sessionRemoveMail{ID: header.ID, From: header.From, To: handle})
	}
	return unread, nil
}

func withdrawSessionRemoveRequests(result *sessionRemoveResult, root, base, name string, plan sessionRemoveRequestPlan, roots []thread.ScanRoot) error {
	for _, owner := range plan.owners {
		args := []string{"--root", root, "--me", reservedHumanHandle, "--owed-by", owner, "--all-requesters", "--older-than", "0", "--reason", sessionRemoveWithdrawalReason(name)}
		if result.DryRun {
			args = append(args, "--dry-run")
		} else {
			args = append(args, "--yes")
		}
		var settled threadSettleResult
		if err := runThreadSettleWithOptions(args, threadSettleOptions{scanAll: true, collect: &settled}); err != nil {
			result.Withdrawals = append(result.Withdrawals, settled.Settled...)
			result.Withdrawals = append(result.Withdrawals, settled.Failed...)
			return sessionRemoveRefuse(ExitActionRequired, "withdrawal_failed", "Session %q was not archived. Withdraw requests owed to %s: %v. Fix that, then run %s again.", name, owner, err, sessionRemoveCommand(base, name))
		}
		result.Withdrawals = append(result.Withdrawals, settled.Settled...)
	}
	if result.DryRun {
		return nil
	}
	verify, err := planSessionRemoveRequestsAcross(roots, base, name)
	if err != nil {
		return err
	}
	if verify.count != 0 {
		return sessionRemoveRefuse(ExitActionRequired, "withdrawal_incomplete", "Session %q was not archived: %d local requests remain open. Run %s again.", name, verify.count, sessionRemoveCommand(base, name))
	}
	return nil
}

func planSessionRemoveLifecycle(result *sessionRemoveResult, child *fsq.DeliveryRoot, base, name, confirm string) (plan sessionRemoveRequestPlan, roots []thread.ScanRoot, err error) {
	if err = sessionRemoveManagedLayoutGuard(child, name); err != nil {
		return
	}
	if err = checkSessionRemoveCompanions(child.Base(), base, name); err != nil {
		return
	}
	if roots, err = thread.SessionRoots(base); err != nil {
		return
	}
	if plan, err = planSessionRemoveRequestsAcross(roots, base, name); err != nil {
		return
	}
	targets, err := planSessionRemoveSeats(child.Base(), base, name)
	if err != nil {
		return
	}
	result.Seats = targets
	err = checkSessionRemoveSeatConfirmation(result, confirm, base, name)
	return plan, roots, err
}

func countSessionRemoveRetained(root *fsq.DeliveryRoot) (deadLetters, armed int, err error) {
	for _, handle := range listSessionAgents(root.Base()) {
		for _, dir := range []string{fsq.AgentDLQNew(root.Base(), handle), fsq.AgentMailboxPath(root.Base(), handle, fsq.MailboxDLQCur)} {
			count, readErr := countPendingMessageFiles(dir)
			if readErr != nil {
				return 0, 0, readErr
			}
			deadLetters += count
		}
		timers, listErr := followup.List(root, handle)
		if listErr != nil {
			return 0, 0, listErr
		}
		armed += len(timers)
	}
	return deadLetters, armed, nil
}

func checkSessionRemoveCompanions(root, base, name string) error {
	paths := []struct{ path, label string }{
		{filepath.Join("extensions", "remote", "v1", "owner.lock"), "amq-remote"},
		{filepath.Join("bridge", "up.pid"), "amq-bridge up"},
		{filepath.Join("extensions", "chat-watch", "run.lock"), "amq-chatwatch"},
	}
	for _, handle := range listSessionAgents(root) {
		paths = append(paths, struct{ path, label string }{filepath.Join("agents", handle, "extensions", "acp-host", "host.lock"), "amq-acp host " + handle})
	}
	for _, companion := range paths {
		path := filepath.Join(root, companion.path)
		active, err := zapgate.ProbeWriterActive(path)
		if err != nil {
			return sessionRemoveRefuse(ExitActionRequired, "companion_unverified", "Probe companion lock %s: %v", companion.path, err)
		}
		if active {
			return sessionRemoveRefuse(ExitActionRequired, "companion_live", "%s holds %s. Stop that companion (Ctrl-C or its service manager), then run %s again.", companion.label, companion.path, sessionRemoveCommand(base, name))
		}
	}
	wake := inspectWakeLock(root, reservedHumanHandle)
	if wake.Exists {
		holder, hasHolder, err := sessionRemoveWakeHolder(wake)
		if err != nil {
			return sessionRemoveRefuse(ExitActionRequired, "user_wake_unverified", "Inspect the user wake for session %q: %v", name, err)
		}
		live := wake.Status == wakeLockValid && !wakeLockStaleFromProcessExamination(wake)
		if hasHolder {
			state, _ := launch.InspectHolder(holder)
			live = state != launch.LeaseStale
		}
		if live {
			return sessionRemoveRefuse(ExitActionRequired, "user_wake_live", "The user wake for session %q is live or unverified. Stop it with Ctrl-C or its service manager, then retry.", name)
		}
	}
	return nil
}

// closeTeamRecordRemedy names the command that closes the record after the
// archive rename. The removal closes the record of an archived session when it
// runs again; amq team close accepts only a declared team.
func closeTeamRecordRemedy(base string, record team.Record) string {
	if record.Origin == team.OriginDeclared {
		return fmt.Sprintf("Run %s to close its declaration", newWakeRemedy("amq", "team", "close", "--root", base, record.Session))
	}
	return fmt.Sprintf("Run %s to close its team record", sessionRemoveCommand(base, record.Session))
}

func recoverSessionRemove(result *sessionRemoveResult, baseRoot *fsq.DeliveryRoot, base, name string) error {
	declaration, declarationErr := team.ReadRecord(base, name)
	if declarationErr != nil && !errors.Is(declarationErr, fs.ErrNotExist) {
		return sessionRemoveRefuse(ExitActionRequired, "recovery_unverified", "Read the declaration for archived session %q: %v", name, declarationErr)
	}
	named, candidates, err := openSessionArchives(baseRoot, base, name)
	if err != nil {
		return err
	}
	defer func() { _ = named.Close() }()
	if declarationErr == nil {
		created, _ := time.Parse(time.RFC3339Nano, declaration.CreatedUTC)
		candidates = candidates[sort.SearchStrings(candidates, created.Format(sessionArchiveTime)):]
	}
	if len(candidates) == 0 || (declarationErr != nil && len(candidates) != 1) {
		return NotFoundError("session %q is not active; archives: %s", name, strings.Join(candidates, ", "))
	}
	selected := candidates[len(candidates)-1]
	if _, err := time.Parse(sessionArchiveTime, selected); err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "recovery_unverified", "Archive name %s for session %q is invalid.", selected, name)
	}
	result.ArchivePath = filepath.Join(named.Base(), selected)
	result.Outcome = "removed"
	if declarationErr == nil {
		result.TeamRecord = declaration.State
	}
	if declaration.State != "open" {
		return nil
	}
	if result.DryRun {
		result.TeamRecord = "would_close"
	} else {
		if _, err := team.CloseRemovedRecord(base, name); err != nil {
			return sessionRemoveRefuse(ExitActionRequired, "team_record_close_failed", "Session %q is archived at %s. %s. (%v)", name, result.ArchivePath, closeTeamRecordRemedy(base, declaration), err)
		}
		result.TeamRecord = "closed"
	}
	return nil
}

// openSessionArchives opens the archive folder of a session and names its
// archives, oldest first.
func openSessionArchives(baseRoot *fsq.DeliveryRoot, base, name string) (*fsq.DeliveryRoot, []string, error) {
	named, err := openSessionRemoveArchiveAncestor(baseRoot, name)
	if err != nil {
		return nil, nil, NotFoundError("session %q not found under %s", name, base)
	}
	if named.Base() != filepath.Join(base, "meta", "session-archive", name) {
		_ = named.Close()
		return nil, nil, NotFoundError("session %q not found under %s", name, base)
	}
	entries, err := os.ReadDir(named.Base())
	if err != nil {
		_ = named.Close()
		return nil, nil, sessionRemoveRefuse(ExitActionRequired, "recovery_unverified", "Read archives for session %q: %v", name, err)
	}
	archives := []string{}
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			continue // a file is never an archive: a file manager leaves its own here
		}
		if !entry.IsDir() {
			_ = named.Close()
			return nil, nil, sessionRemoveRefuse(ExitActionRequired, "recovery_unverified", "Archive %s under session %q is not a plain directory.", entry.Name(), name)
		}
		archives = append(archives, entry.Name())
	}
	return named, archives, nil
}

func openSessionRemoveArchiveAncestor(baseRoot *fsq.DeliveryRoot, name string) (*fsq.DeliveryRoot, error) {
	parent, err := baseRoot.OpenDirectChild("meta")
	if err != nil {
		return nil, err
	}
	for _, part := range []string{"session-archive", name} {
		next, err := parent.OpenDirectChild(part)
		if errors.Is(err, os.ErrNotExist) {
			return parent, nil
		}
		if err != nil {
			return nil, errors.Join(err, parent.Close())
		}
		_ = parent.Close()
		parent = next
	}
	return parent, nil
}

func prepareSessionRemoveArchiveParent(baseRoot, child *fsq.DeliveryRoot, name string, dryRun bool) (*fsq.DeliveryRoot, error) {
	open := openSessionRemoveArchiveAncestor
	if !dryRun {
		open = openSessionRemoveArchiveParent
	}
	parent, err := open(baseRoot, name)
	if err != nil {
		return nil, sessionRemoveRefuse(ExitActionRequired, "archive_parent_unavailable", "Inspect archive parent for session %q before withdrawal: %v", name, err)
	}
	if !sameSessionFilesystem(child.Base(), parent.Base()) {
		_ = parent.Close()
		return nil, sessionRemoveRefuse(ExitActionRequired, "archive_parent_cross_device", "Archive parent for session %q is on another filesystem; no requests were withdrawn.", name)
	}
	return parent, nil
}

// sameSessionFilesystem reports whether a rename can move one folder beside the
// other. An unknown filesystem is not the same.
func sameSessionFilesystem(a, b string) bool {
	aID, bID := treeIdentityTokens(a, b)
	left, right := strings.Split(aID, ":"), strings.Split(bID, ":")
	return len(left) == 4 && len(right) == 4 && left[2] == right[2]
}

func openSessionRemoveArchiveParent(base *fsq.DeliveryRoot, name string) (*fsq.DeliveryRoot, error) {
	meta, err := base.OpenOrCreateDirectChild("meta", 0o700)
	if err != nil {
		return nil, err
	}
	defer func() { _ = meta.Close() }()
	archive, err := meta.OpenOrCreateDirectChild("session-archive", 0o700)
	if err != nil {
		return nil, err
	}
	defer func() { _ = archive.Close() }()
	return archive.OpenOrCreateDirectChild(name, 0o700)
}
