package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const sessionRemoveSchema = "amq/session-remove/v1"

// Archive crash-point seams are nil-equivalent no-ops outside tests.
var beforeSessionRemoveArchive = func() {}
var afterSessionRemoveRename = func() {}

type sessionRemoveSeat struct {
	Handle    string `json:"handle"`
	State     string `json:"state"`
	WakeState string `json:"wake_state,omitempty"`
}

type sessionRemoveResult struct {
	Schema           string                  `json:"schema"`
	Session          string                  `json:"session"`
	Outcome          string                  `json:"outcome"`
	Reason           string                  `json:"reason,omitempty"`
	DryRun           bool                    `json:"dry_run"`
	Seats            []sessionRemoveSeat     `json:"seats"`
	Withdrawals      []threadSettleEntryJSON `json:"withdrawals"`
	ArchivePath      string                  `json:"archive_path,omitempty"`
	TeamRecord       string                  `json:"team_record"`
	UserUnread       int                     `json:"user_unread"`
	LateUnread       int                     `json:"late_unread,omitempty"`
	LateOpenRequests int                     `json:"late_open_requests,omitempty"`
	ExitCode         int                     `json:"exit_code"`
	Remedy           string                  `json:"remedy,omitempty"`
	archived         bool
}

type sessionRemoveRefusal struct {
	code   int
	reason string
	remedy string
}

func (e *sessionRemoveRefusal) Error() string { return e.remedy }

func sessionRemoveRefuse(code int, reason, format string, args ...any) error {
	return &sessionRemoveRefusal{code: code, reason: reason, remedy: fmt.Sprintf(format, args...)}
}

type sessionRemoveRequestPlan struct {
	owners []string
	count  int
}

func runSessionRemove(args []string) error {
	fs := flag.NewFlagSet("session remove", flag.ContinueOnError)
	common := addCommonFlags(fs)
	dryRun := fs.Bool("dry-run", false, "Inspect without stopping seats, withdrawing requests, or archiving")
	wait := fs.Duration("wait", launch.DefaultCloseStopWait, "Wait deadline for seat exit and wake cleanup (1s..120s)")
	usage := usageWithFlags(fs, "amq session remove <name> [--dry-run] [--wait DURATION] [--json]",
		"Stop idle coop seats, withdraw local requests, archive a session, and close its declared team record.",
		"Run from an unpinned owner terminal. Live non-Pi seats must be exited in their terminals first. Managed layouts use amq launch close. No mail is deleted.")
	name, flagArgs, peelErr := peelSessionCreateName(fs, args)
	if peelErr != nil {
		flagArgs = args
	}
	if handled, err := parseFlagsAllowPositionals(fs, flagArgs, usage); handled || err != nil {
		return err
	}
	if peelErr != nil {
		return peelErr
	}
	if fs.NArg() != 0 || strings.TrimSpace(name) == "" {
		return UsageError("amq session remove requires exactly one session name")
	}
	if *wait < launch.MinCloseStopWait || *wait > launch.MaxCloseStopWait {
		return UsageError("--wait must be between 1s and 120s")
	}
	result := sessionRemoveResult{
		Schema: sessionRemoveSchema, Session: name, Outcome: "action_required", DryRun: *dryRun,
		Seats: []sessionRemoveSeat{}, Withdrawals: []threadSettleEntryJSON{}, TeamRecord: "absent",
	}
	err := runSessionRemoveOperation(&result, common, name, *wait)
	if err != nil {
		var refusal *sessionRemoveRefusal
		if errors.As(err, &refusal) {
			result.ExitCode, result.Reason, result.Remedy = refusal.code, refusal.reason, refusal.remedy
		} else {
			result.ExitCode = GetExitCode(err)
			result.Reason = map[int]string{ExitUsage: "invalid_invocation", ExitNotFound: "session_not_found", ExitTimeout: "stop_timed_out", ExitContextMismatch: "context_mismatch", ExitActionRequired: "action_required"}[result.ExitCode]
			if result.Reason == "" {
				result.Reason = "local_error"
			}
			result.Remedy = err.Error()
		}
		if result.archived {
			result.Outcome = "archived"
		}
		if common.JSON {
			if writeErr := writeJSON(os.Stdout, result); writeErr != nil {
				return errors.Join(err, writeErr)
			}
		}
		if GetExitCode(err) == result.ExitCode {
			return err
		}
		return WithExitCode(result.ExitCode, err)
	}
	result.ExitCode = ExitSuccess
	if common.JSON {
		return writeJSON(os.Stdout, result)
	}
	stopped, exited, noRecord := 0, 0, 0
	for _, seat := range result.Seats {
		switch seat.State {
		case "stopped", "would_stop":
			stopped++
		case "already_exited":
			exited++
		case "no_record":
			noRecord++
		}
	}
	verb := "Removed"
	if result.DryRun {
		verb = "Would remove"
	}
	requestCount := 0
	for _, withdrawal := range result.Withdrawals {
		requestCount += withdrawal.Count
	}
	return writeStdout("%s session %q: %d stopped, %d already exited, %d no record; withdrew %d requests in %d groups; user unread %d; archive %s; team record %s.\n",
		verb, name, stopped, exited, noRecord, requestCount, len(result.Withdrawals), result.UserUnread, result.ArchivePath, result.TeamRecord)
}

func runSessionRemoveOperation(result *sessionRemoveResult, common *commonFlags, name string, wait time.Duration) error {
	if err := validateSessionName(name); err != nil {
		return UsageError("invalid session: %v", err)
	}
	base, err := sessionBaseRoot(common.Root)
	if err != nil {
		return err
	}
	if common.Me != "" && common.Me != reservedHumanHandle {
		return ContextMismatchError("amq session remove: only an unpinned owner terminal may remove a session")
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
	child, err := baseRoot.OpenDirectChild(name)
	if errors.Is(err, os.ErrNotExist) {
		return NotFoundError("session %q not found under %s", name, base)
	}
	if err != nil {
		return ContextMismatchError("session %q is not a stable direct child of the base: %v", name, err)
	}
	defer func() { _ = child.Close() }()
	if err := routeValidateRemovedSession(child.Base()); err != nil {
		return err
	}
	if err := sessionRemoveManagedLayoutGuard(child, name); err != nil {
		return err
	}
	result.UserUnread, err = sessionRemoveUnread(child.Base(), reservedHumanHandle, name)
	if err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "mailbox_unverified", "Read the user inbox before removal: %v", err)
	}
	declaration, err := team.ReadRecord(base, name)
	if err == nil {
		result.TeamRecord = declaration.State
	} else if !errors.Is(err, fs.ErrNotExist) {
		return sessionRemoveRefuse(ExitActionRequired, "team_record_unreadable", "Read the team record for session %q before removal: %v", name, err)
	}
	requestPlan, err := planSessionRemoveRequests(child.Base(), name)
	if err != nil {
		return err
	}
	targets, runtimes, err := planSessionRemoveSeats(child.Base(), base, name)
	if err != nil {
		return err
	}
	plan, handle, reason, err := planStopCloseSeats(launch.StopSeatsRequest{
		Root: child, Targets: targets, Runtimes: runtimes, DryRun: result.DryRun, Wait: wait, StopLive: true,
	})
	if err != nil {
		markSessionRemoveTargetRefused(targets, handle)
		copySessionRemoveSeats(result, targets)
		remedy := err.Error()
		if strings.Contains(remedy, "no matching launch execution ticket") {
			remedy = fmt.Sprintf("Seat %s is still running but has no matching launch execution ticket. Exit it in its terminal, then run amq session remove %s again.", handle, name)
		}
		return sessionRemoveRefuse(ExitActionRequired, reason, "%s", remedy)
	}
	if !result.DryRun {
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		handle, reason, err = plan.Apply(ctx, targets, func() error { return child.VerifyBase() })
		if err != nil {
			code := ExitActionRequired
			if reason == "stop_timed_out" || errors.Is(err, context.DeadlineExceeded) {
				code = ExitTimeout
			}
			copySessionRemoveSeats(result, targets)
			return sessionRemoveRefuse(code, reason, "Session %q was not archived. Seat %s: %v", name, handle, err)
		}
	}
	copySessionRemoveSeats(result, targets)
	if err := withdrawSessionRemoveRequests(result, child.Base(), name, requestPlan); err != nil {
		return err
	}
	result.ArchivePath = filepath.Join(base, "meta", "session-archive", name, time.Now().UTC().Format("20060102T150405.000000000Z"))
	if result.DryRun {
		result.Outcome = "would_remove"
		if declaration.State == "open" && declaration.Origin == team.OriginDeclared {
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
		if unread != 0 {
			return sessionRemoveRefuse(ExitActionRequired, "seat_unread_mail", "Seat %s received %d messages during removal. Drain them as that seat, then retry; the queue is not archived.", handle, unread)
		}
	}
	if err := child.VerifyBase(); err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "session_changed", "Session %q changed before archive: %v", name, err)
	}
	admission, err := admitZapGate(base)
	if err != nil {
		return err
	}
	defer admission.Release()
	archiveParent, err := openSessionRemoveArchiveParent(baseRoot, name)
	if err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "archive_parent_unavailable", "Session %q was not archived. Inspect its archive parent: %v", name, err)
	}
	_ = archiveParent.Close()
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
		if declaration.State == "open" && declaration.Origin == team.OriginDeclared {
			remedy += fmt.Sprintf(" Close its declaration with: amq team close %s.", name)
		}
		return sessionRemoveRefuse(ExitActionRequired, "archive_sync_failed", "%s", remedy)
	}
	if declaration.State == "open" && declaration.Origin == team.OriginDeclared {
		if _, err := team.CloseDeclaredRecord(base, name); err != nil {
			return sessionRemoveRefuse(ExitActionRequired, "team_record_close_failed", "Session %q is archived at %s. Close its declaration with: amq team close %s (%v)", name, result.ArchivePath, name, err)
		}
		result.TeamRecord = "closed"
	}
	lateUnread, lateOpen, err := scanSessionRemoveArchive(result.ArchivePath, name, result.UserUnread)
	if err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "archive_recheck_failed", "Session %q is archived at %s, but its final activity scan failed: %v", name, result.ArchivePath, err)
	}
	result.LateUnread, result.LateOpenRequests = lateUnread, lateOpen
	if lateUnread != 0 || lateOpen != 0 {
		return sessionRemoveRefuse(ExitActionRequired, "late_delivery", "Session %q is archived at %s with %d new unread messages and %d open requests. Inspect the archive and settle or route that activity manually.", name, result.ArchivePath, lateUnread, lateOpen)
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
		return sessionRemoveRefuse(ExitActionRequired, "managed_layout", "Session %q has a managed layout. Run amq launch close --session %s --stop, then retry.", name, name)
	} else if !errors.Is(err, os.ErrNotExist) {
		return sessionRemoveRefuse(ExitActionRequired, "launch_state_unresolved", "Inspect the managed launch binding for session %q: %v", name, err)
	}
	if _, err := launch.LoadJournal(root); err == nil {
		return sessionRemoveRefuse(ExitActionRequired, "managed_layout", "Session %q has a managed launch journal. Run amq launch close --session %s --stop, then retry.", name, name)
	} else if !errors.Is(err, os.ErrNotExist) {
		return sessionRemoveRefuse(ExitActionRequired, "launch_state_unresolved", "Inspect the managed launch journal for session %q: %v", name, err)
	}
	return nil
}

func planSessionRemoveRequests(root, name string) (sessionRemoveRequestPlan, error) {
	_, reduced, err := thread.ScanObligations([]thread.ScanRoot{{Session: name, Root: root}}, time.Time{}, func(path string, err error) error {
		return fmt.Errorf("read request evidence %s: %w", path, err)
	})
	if err != nil {
		return sessionRemoveRequestPlan{}, sessionRemoveRefuse(ExitActionRequired, "requests_unverified", "Read requests for session %q: %v", name, err)
	}
	if len(reduced.Skipped)+len(reduced.Unresolved)+len(reduced.Ambiguous) != 0 {
		return sessionRemoveRequestPlan{}, sessionRemoveRefuse(ExitActionRequired, "requests_unverified", "Session %q has unreadable or ambiguous request history; resolve it before removal.", name)
	}
	for _, routed := range reduced.OutboundOpeners {
		if routed.Session == name {
			return sessionRemoveRequestPlan{}, sessionRemoveRefuse(ExitActionRequired, "cross_session_request", "Session %q has cross-session request %s. Settle it in the receiving session before removal.", name, routed.ID)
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
			return sessionRemoveRequestPlan{}, sessionRemoveRefuse(ExitActionRequired, "cross_session_request", "Session %q has cross-session request %s. Settle it before removal.", name, obligation.Opener.ID)
		}
		if localRequester && localOwner {
			owners[obligation.Owner.Handle] = true
			plan.count++
		}
	}
	for owner := range owners {
		plan.owners = append(plan.owners, owner)
	}
	sort.Strings(plan.owners)
	return plan, nil
}

func planSessionRemoveSeats(root, base, name string) ([]launch.LayoutCloseTarget, map[string]launch.SeatStopRuntime, error) {
	scope := inventoryDeliveryRoot(root, base)
	if scope.Err != nil || len(scope.Skipped) != 0 {
		return nil, nil, sessionRemoveRefuse(ExitActionRequired, "mailbox_unverified", "Inspect every mailbox in session %q before removal.", name)
	}
	handles := make([]string, 0, len(scope.Agents))
	for _, agent := range scope.Agents {
		if agent.Handle != reservedHumanHandle {
			handles = append(handles, agent.Handle)
		}
	}
	rootID, _ := treeIdentityTokens(root, base)
	entries, err := harnessidentity.ExecListCurrentFor([]harnessidentity.ExecCurrentRoot{{Root: root, RootID: rootID, Handles: handles}})
	if err != nil {
		return nil, nil, sessionRemoveRefuse(ExitActionRequired, "runtime_unverified", "Read coop process identities for session %q: %v", name, err)
	}
	records := map[string]harnessidentity.ExecEntry{}
	for _, entry := range entries {
		records[entry.Record.Me] = entry
	}
	targets := []launch.LayoutCloseTarget{}
	evidence := map[string]launch.SeatStopRuntime{}
	for _, agent := range scope.Agents {
		if agent.Handle == reservedHumanHandle {
			continue
		}
		handle := agent.Handle
		if len(agent.MailboxIssues) != 0 || agent.PresenceErr != nil {
			return nil, nil, sessionRemoveRefuse(ExitActionRequired, "mailbox_unverified", "Seat %s has unreadable mailbox or presence state. Inspect it, then retry.", handle)
		}
		unread, err := sessionRemoveUnread(root, handle, name)
		if err != nil {
			return nil, nil, sessionRemoveRefuse(ExitActionRequired, "mailbox_unverified", "Seat %s has unreadable inbox state: %v", handle, err)
		}
		if unread != 0 {
			return nil, nil, sessionRemoveRefuse(ExitActionRequired, "seat_unread_mail", "Seat %s has %d unread messages. Drain them as that seat, then run amq session remove %s again.", handle, unread, name)
		}
		target := launch.LayoutCloseTarget{Handle: handle, StopState: "no_record", WakeState: "unknown", Outcome: "not_attempted"}
		provider := ""
		if agent.Registration.Identity != nil {
			provider = agent.Registration.Identity.Harness
		}
		record, hasRecord := records[handle]
		var holder launch.HolderIdentity
		hasHolder := false
		if hasRecord {
			provider = record.Record.Harness
			holder = record.Record.Holder
			hasHolder = true
		}
		wake := inspectWakeLock(root, handle)
		wakeHolder, hasWakeHolder, err := sessionRemoveWakeHolder(wake)
		if err != nil {
			return nil, nil, sessionRemoveRefuse(ExitActionRequired, "wake_unverified", "Seat %s: %v", handle, err)
		}
		if hasWakeHolder {
			if hasHolder {
				if holder.PID != wakeHolder.PID || holder.ProcessStart != wakeHolder.ProcessStart || launch.CompareBootID(holder.BootID, wakeHolder.BootID) != launch.BootIDMatch {
					return nil, nil, sessionRemoveRefuse(ExitActionRequired, "seat_ownership_unverified", "Seat %s has different process identities in its exec record and wake.", handle)
				}
				wakeHolder.PIDNamespace = holder.PIDNamespace
			}
			holder, hasHolder = wakeHolder, true
		}
		if hasHolder {
			state, why := launch.InspectHolder(holder)
			switch state {
			case launch.LeaseStale:
				target.StopState = "already_exited"
			case launch.LeaseValid:
				if launch.RunsUnderProcess(holder) {
					return nil, nil, sessionRemoveRefuse(ExitContextMismatch, "caller_in_target_session", "Run amq session remove from outside seat %s.", handle)
				}
				if provider != launch.PiProvider {
					if provider == "" {
						provider = "unknown"
					}
					return nil, nil, sessionRemoveRefuse(ExitActionRequired, "stop_preconditions_unproven", "Seat %s (%s) is still running. Exit it in its terminal, then run amq session remove %s again.", handle, provider, name)
				}
				target.StopState = "still_running"
			default:
				return nil, nil, sessionRemoveRefuse(ExitActionRequired, "seat_ownership_unverified", "Seat %s process state is not verified (%s). Exit it in its terminal, then retry.", handle, why)
			}
			evidence[handle] = launch.SeatStopRuntime{Provider: provider, Holder: holder}
		} else {
			if sessionRemovePresenceLive(agent.Presence, time.Now()) {
				return nil, nil, sessionRemoveRefuse(ExitActionRequired, "seat_live", "Seat %s has live presence (running or background activity). Exit it in its terminal, then run amq session remove %s again.", handle, name)
			}
			if wake.Exists && wake.Status == wakeLockValid && !wakeLockStaleFromProcessExamination(wake) {
				return nil, nil, sessionRemoveRefuse(ExitActionRequired, "seat_ownership_unverified", "Seat %s has a live wake but no verified seat process. Stop it in its terminal, then retry.", handle)
			}
		}
		targets = append(targets, target)
	}
	return targets, evidence, nil
}

func sessionRemovePresenceLive(p *presence.Presence, now time.Time) bool {
	if p == nil || p.HookActivity == nil {
		return false
	}
	activity := p.HookActivity
	if activity.State != "running" && !activity.BackgroundActive {
		return false
	}
	observedAt, err := time.Parse(time.RFC3339Nano, activity.ObservedAt)
	return err != nil || now.Sub(observedAt) < boardcontract.DefaultLivenessWindow
}

func scanSessionRemoveArchive(root, name string, userUnreadBaseline int) (int, int, error) {
	lateUnread := 0
	for _, handle := range listSessionAgents(root) {
		unread, err := sessionRemoveUnread(root, handle, name)
		if err != nil {
			return 0, 0, fmt.Errorf("read %s inbox: %w", handle, err)
		}
		if handle == reservedHumanHandle {
			unread -= userUnreadBaseline
			if unread < 0 {
				unread = 0
			}
		}
		lateUnread += unread
	}
	_, reduced, err := thread.ScanObligations([]thread.ScanRoot{{Session: name, Root: root}}, time.Time{}, func(path string, err error) error {
		return fmt.Errorf("read request evidence %s: %w", path, err)
	})
	if err != nil {
		return 0, 0, err
	}
	if len(reduced.Skipped)+len(reduced.Unresolved)+len(reduced.Ambiguous) != 0 {
		return 0, 0, errors.New("archived request history is unreadable or ambiguous")
	}
	lateOpen := 0
	for _, obligation := range reduced.Obligations {
		if obligation.Open() {
			lateOpen++
		}
	}
	for _, routed := range reduced.OutboundOpeners {
		if routed.Session == name {
			lateOpen++
		}
	}
	return lateUnread, lateOpen, nil
}

func sessionRemoveUnread(root, handle, name string) (int, error) {
	dir := fsq.AgentInboxNew(root, handle)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, entry := range entries {
		if !opsMessageEntry(entry) {
			continue
		}
		header, err := format.ReadHeaderFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return 0, err
		}
		message := thread.EntryFromHeader(header)
		message.Occurrences = []thread.Occurrence{{Session: name, Agent: handle, Dir: fsq.MailboxInboxNew}}
		withdrawal, ownWithdrawal := thread.OwnerWithdrawalFrom(&message)
		recipient := false
		for _, to := range header.To {
			recipient = recipient || to == handle
		}
		if ownWithdrawal && recipient && withdrawal.Reason == fmt.Sprintf("session %q removed", name) &&
			header.Notify == format.NotifyPassive && header.Priority == format.PriorityLow && strings.TrimSuffix(entry.Name(), ".md") == header.ID {
			continue
		}
		count++
	}
	return count, nil
}

func markSessionRemoveTargetRefused(targets []launch.LayoutCloseTarget, handle string) {
	for i := range targets {
		if handle == "" || targets[i].Handle == handle {
			targets[i].Outcome = "refused"
		}
	}
}

func copySessionRemoveSeats(result *sessionRemoveResult, targets []launch.LayoutCloseTarget) {
	result.Seats = make([]sessionRemoveSeat, 0, len(targets))
	for _, target := range targets {
		result.Seats = append(result.Seats, sessionRemoveSeat{Handle: target.Handle, State: target.StopState, WakeState: target.WakeState})
	}
}

func withdrawSessionRemoveRequests(result *sessionRemoveResult, root, name string, plan sessionRemoveRequestPlan) error {
	for _, owner := range plan.owners {
		args := []string{"--root", root, "--me", reservedHumanHandle, "--owed-by", owner, "--all-requesters", "--older-than", "0", "--reason", fmt.Sprintf("session %q removed", name)}
		if result.DryRun {
			args = append(args, "--dry-run")
		} else {
			args = append(args, "--yes")
		}
		var settled threadSettleResult
		if err := runThreadSettleWithOptions(args, threadSettleOptions{scanAll: true, collect: &settled}); err != nil {
			result.Withdrawals = append(result.Withdrawals, settled.Settled...)
			result.Withdrawals = append(result.Withdrawals, settled.Failed...)
			return sessionRemoveRefuse(ExitActionRequired, "withdrawal_failed", "Session %q was not archived. Withdraw requests owed to %s: %v", name, owner, err)
		}
		result.Withdrawals = append(result.Withdrawals, settled.Settled...)
	}
	if result.DryRun {
		return nil
	}
	verify, err := planSessionRemoveRequests(root, name)
	if err != nil {
		return err
	}
	if verify.count != 0 {
		return sessionRemoveRefuse(ExitActionRequired, "withdrawal_incomplete", "Session %q was not archived: %d local requests remain open.", name, verify.count)
	}
	return nil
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
