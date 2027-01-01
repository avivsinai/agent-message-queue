package launch

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// SeatRemoveRequest removes one exited, undeclared tmux seat from a running
// managed layout without touching surviving sibling seats, conversations, or
// mailboxes.
type SeatRemoveRequest struct {
	Context           context.Context
	ProjectRoot       string
	Session           string
	Handle            string
	Root              *fsq.DeliveryRoot
	Admission         *zapgate.Handle
	LoadConfig        func() (ProjectConfig, error)
	Backends          map[string]Backend
	HostIdentity      string
	Generation        string // --if-generation CAS token
	DryRun            bool
	Stop              bool
	Wait              time.Duration
	CheckCaller       func(root *fsq.DeliveryRoot, allHandles []string) (string, error)
	CheckTargetVacant func(root *fsq.DeliveryRoot, handle string) (string, error)
	PlanStopSeats     func(StopSeatsRequest) (StopSeatPlan, string, string, error)
	CheckSeatRuntime  func(ExecutionTicket, SeatRuntimeState) (string, error)
	CrashHook         func(stage string) error
}

func newSeatRemoveResult(req SeatRemoveRequest) SeatReplaceResult {
	r := SeatReplaceResult{
		Schema:            SeatSchema,
		Operation:         SeatOpRemove,
		Session:           req.Session,
		Handle:            req.Handle,
		DryRun:            req.DryRun,
		Binding:           "retained",
		SiblingsUntouched: []string{},
		Target: SeatReplaceTarget{
			Handle:       req.Handle,
			Conversation: "preserved",
			Mailbox:      "preserved",
		},
	}
	if req.Stop {
		wait := req.Wait
		if wait == 0 {
			wait = DefaultCloseStopWait
		}
		r.Stop = true
		r.WaitSeconds = wait.Seconds()
	}
	return r
}

func buildSeatRemoveCandidateBinding(baseline BindingRecord, handle, targetRev string) BindingRecord {
	cand := baseline
	cand.Revision = targetRev
	kept := make([]ResourceIdentity, 0, len(baseline.Resources.Resources))
	for _, res := range baseline.Resources.Resources {
		if res.Agent == handle {
			continue
		}
		kept = append(kept, res)
	}
	cand.Resources = ResourceIdentitySet{Version: baseline.Resources.Version, Resources: kept}
	return cand
}

func newSeatRemoveJournal(req SeatRemoveRequest, baseline BindingRecord, priorTicket *ExecutionTicket, targetRev, oldResource string) (LaunchJournal, error) {
	projectPath, projectPhysical, err := canonicalDirectory(req.ProjectRoot)
	if err != nil {
		return LaunchJournal{}, err
	}
	rootPath, rootPhysical, err := canonicalDirectory(req.Root.Base())
	if err != nil {
		return LaunchJournal{}, err
	}
	return LaunchJournal{
		BootID:           baseline.BootID,
		Version:          JournalVersion,
		Phase:            JournalIntent,
		ProjectIdentity:  projectPath,
		RootIdentity:     rootPath,
		ProjectPhysical:  projectPhysical,
		RootPhysical:     rootPhysical,
		Session:          req.Session,
		Backend:          baseline.Backend,
		Profile:          baseline.Profile,
		HostIdentity:     baseline.HostIdentity,
		InstanceIdentity: baseline.InstanceIdentity,
		LaunchNonce:      targetRev,
		CreatedAt:        time.Now().UTC(),
		SeatOp: &SeatOpIntent{
			Operation:      SeatOpRemove,
			Handle:         req.Handle,
			Phase:          SeatOpPhaseIntent,
			Baseline:       baseline,
			PriorTicket:    priorTicket,
			TargetRevision: targetRev,
			OldResource:    oldResource,
		},
	}, nil
}

// RemoveSeat executes Slice 2 of `amq launch seat remove` (declaration-first on
// tmux): refuses while `--handle` is declared in `.amq/launch.json` or is the
// last bound seat, closes only a positively verified dead pane (or skips close
// when globally absent), retires the exact execution ticket via
// RetireRemovedSeatTicket, preserves conversation and mailbox, and rotates
// BindingRecord.Revision while keeping LaunchNonce immutable.
func RemoveSeat(req SeatRemoveRequest) SeatReplaceResult {
	if req.Context == nil {
		req.Context = context.Background()
	}
	r := newSeatRemoveResult(req)
	if req.Root == nil || req.Session == "" || fsq.ValidateHandle(req.Handle) != nil {
		r.refuse("invalid_invocation", "provide a valid session root and agent handle")
		return r
	}

	// Check for an existing launch journal before reading binding so an
	// interrupted seat remove for this handle converges deterministically.
	journal, hasJournal, jErr := loadOptionalJournal(req.Root)
	if jErr != nil {
		r.refuse("launch_journal_unresolved", fmt.Sprintf("unreadable launch journal: %v", jErr))
		return r
	}
	if hasJournal {
		if journal.SeatOp != nil && journal.SeatOp.Operation == SeatOpRemove && journal.SeatOp.Handle == req.Handle {
			return recoverRemoveSeatOp(req, journal, r)
		}
		r.refuse("launch_journal_unresolved", "resolve the existing launch recovery journal before removing a seat")
		return r
	}

	binding, hasBinding, bErr := loadOptionalBinding(req.Root)
	if bErr != nil {
		r.refuse("binding_unreadable", bErr.Error())
		return r
	}
	if !hasBinding {
		r.refuse("binding_absent", fmt.Sprintf("no active managed launch binding exists for session %s", req.Session))
		return r
	}
	r.setBackend(binding.Backend)
	r.setBindingGenerations(binding)

	// Independent caller guard across all bound handles before any other check.
	allHandles := boundHandlesSorted(binding)
	if err := verifyCallerOutsideBoundSeats(req.Root, binding, allHandles); err != nil {
		r.refuse("caller_in_target_session", err.Error())
		return r
	}
	if req.CheckCaller != nil {
		if reason, rtErr := req.CheckCaller(req.Root, allHandles); rtErr != nil {
			if reason == "" {
				reason = "runtime_unverified"
			}
			r.refuse(reason, rtErr.Error())
			return r
		}
	}

	if req.Generation != "" && req.Generation != binding.EffectiveGeneration() {
		r.refuse("generation_mismatch", fmt.Sprintf("preview the current generation %s before removing %s", binding.EffectiveGeneration(), req.Handle))
		return r
	}

	// Refuse if any bound handle (including target) has an unresolved FreshReplace attempt.
	if pendingHandle, err := unresolvedFreshSeatReplace(req.Root, binding, ""); err != nil {
		r.refuse("ticket_unverified", err.Error())
		return r
	} else if pendingHandle != "" {
		r.refuse("seat_replace_unresolved", unresolvedReplaceRemedy(req.Root, req.Session, pendingHandle))
		return r
	}

	switch binding.Backend {
	case LauncherRex:
		return removeRexSeat(req, binding, r)
	case LauncherGhostty:
		return removeGhosttySeat(req, binding, r)
	case LauncherCMux:
		return removeCmuxSeat(req, binding, r)
	case LauncherTMux:
	default:
		r.refuse("seat_backend_unsupported", fmt.Sprintf("seat remove currently supports tmux, rex, ghostty, and cmux (bound backend is %s)", binding.Backend))
		return r
	}
	tmuxBackend, err := resolveTmuxSeatBackend(req.Backends, binding)
	if err != nil {
		r.refuse("backend_unverified", err.Error())
		return r
	}

	targetRes, count := findBoundResource(binding, req.Handle)
	if count != 1 {
		r.refuse("seat_not_bound", fmt.Sprintf("handle %s is not uniquely bound in session %s", req.Handle, req.Session))
		return r
	}
	r.Target.PreviousResource = targetRes.OpaqueID
	siblings := siblingHandlesSorted(binding, req.Handle)
	r.SiblingsUntouched = siblings
	if len(siblings) == 0 {
		r.refuse("last_bound_seat", fmt.Sprintf("%s is the last remaining bound seat in session %s; run amq launch close --session %s [--stop]", req.Handle, req.Session, req.Session))
		return r
	}

	// Declaration-first guard: fail closed if .amq/launch.json is missing,
	// unreadable, invalid, or still declares --handle.
	if reason, dErr := verifyHandleUndeclared(req.LoadConfig, req.Handle); dErr != nil {
		r.refuse(reason, dErr.Error())
		return r
	}

	// Load and validate target execution ticket (when present), including the
	// pre-spawn Codex acquisition guard and recorded holder staleness.
	priorTicket, hasPriorTicket, tErr := loadOptionalExecutionTicket(req.Root, req.Handle)
	if tErr != nil {
		r.refuse("ticket_unverified", tErr.Error())
		return r
	}
	var priorTicketPtr *ExecutionTicket
	if hasPriorTicket {
		if err := validateSeatTicketForBinding(req.Root, binding, targetRes, priorTicket); err != nil {
			r.refuse("ticket_unverified", err.Error())
			return r
		}
		if priorTicket.Provider == CodexProvider && priorTicket.PreSpawnAcquire && priorTicket.State != ExecutionAcknowledged {
			r.refuse("ticket_acquisition_in_progress", fmt.Sprintf("codex pre-spawn acquisition for %s is not acknowledged; resolve it before removing", req.Handle))
			return r
		}
		if !verifyRemoveTicketHoldersStale(&priorTicket, req.Handle, req.Stop, &r) {
			return r
		}
		pt := priorTicket
		priorTicketPtr = &pt
	}

	// Verify surviving siblings and container ownership before inspecting target pane.
	if err := verifyTmuxContainerForRemove(req.Context, tmuxBackend, binding); err != nil {
		r.refuse("layout_unverified", err.Error())
		return r
	}
	if err := verifySiblingsInContainerForRemove(req.Context, tmuxBackend, binding, req.Handle); err != nil {
		r.refuse("layout_unverified", err.Error())
		return r
	}

	oldPaneID, ok := parseTmuxPaneResource(targetRes.OpaqueID)
	if !ok {
		r.refuse("invalid_bound_resource", fmt.Sprintf("bound resource %q for %s is not a tmux pane", targetRes.OpaqueID, req.Handle))
		return r
	}
	deadView, panePresent, pReason, pErr := inspectTmuxPaneForRemove(req.Context, tmuxBackend, binding, oldPaneID, req.Handle, priorTicketPtr, req.Stop)
	if pErr != nil {
		if pReason == "seat_live_or_unverified" || strings.HasPrefix(pReason, "stop_") {
			r.Target.StopSeam = "none"
			r.Target.StopState = "still_running"
		}
		r.refuse(pReason, pErr.Error())
		return r
	}

	// Preflight vacancy / --stop leftover wake retirement.
	r.Target.StopSeam = "none"
	r.Target.StopState = "already_exited"
	r.Target.WakeState = "none"
	stopPlan, stopTargets, ok := preflightRemoveVacancyOrStop(req, binding, targetRes.OpaqueID, priorTicketPtr, &r)
	if !ok {
		return r
	}
	if req.Stop && len(stopTargets) > 0 && stopTargets[0].StopState != "" {
		r.Target.StopState = stopTargets[0].StopState
	}

	if req.DryRun {
		state, lErr := inspectLeaseLocked(req.Root)
		if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
			r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
			return r
		}
		r.Target.Ticket = "absent"
		if hasPriorTicket {
			r.Target.Ticket = "would_remove"
		}
		r.Outcome = "would_remove"
		r.Reason = "would_remove"
		r.ExitCode = 0
		r.ActionRequired = false
		r.Remedy = nil
		return r
	}

	targetRev, err := generateNonce()
	if err != nil {
		r.refuse("internal_error", err.Error())
		return r
	}

	// Acquire session lease and sorted handle locks for all bound handles.
	lease, err := AcquireLease(req.Root, targetRev, req.Admission)
	if err != nil {
		r.refuse(seatLeaseErrorReason(err), seatLeaseErrorRemedy(err))
		return r
	}
	defer func() {
		if relErr := lease.Release(); relErr != nil && r.ExitCode == 0 {
			r.refuse("lease_release_failed", relErr.Error())
		}
	}()
	if err := lease.LockHandles(boundHandlesSorted(binding)...); err != nil {
		r.refuse("handle_lock_unavailable", err.Error())
		return r
	}

	// Revalidate under the held lease before any mutation.
	if _, jPresent, jErr := loadOptionalJournal(req.Root); jErr != nil || jPresent {
		r.refuse("launch_journal_unresolved", "a competing launch journal appeared before seat removal")
		return r
	}
	liveBinding, bErr := LoadBinding(req.Root)
	if bErr != nil || !reflect.DeepEqual(liveBinding, binding) {
		r.refuse("binding_changed", "launch binding changed before seat removal")
		return r
	}
	if req.Generation != "" && req.Generation != liveBinding.EffectiveGeneration() {
		r.refuse("generation_mismatch", "preview the current generation before removing the seat")
		return r
	}
	if pendingHandle, err := unresolvedFreshSeatReplace(req.Root, binding, ""); err != nil || pendingHandle != "" {
		r.refuse("seat_replace_unresolved", "a competing seat replacement appeared before seat removal")
		return r
	}
	if reason, dErr := verifyHandleUndeclared(req.LoadConfig, req.Handle); dErr != nil {
		r.refuse(reason, dErr.Error())
		return r
	}
	if err := verifyTmuxContainerForRemove(req.Context, tmuxBackend, binding); err != nil {
		r.refuse("layout_changed", err.Error())
		return r
	}
	if err := verifySiblingsInContainerForRemove(req.Context, tmuxBackend, binding, req.Handle); err != nil {
		r.refuse("layout_changed", err.Error())
		return r
	}
	if err := verifyTicketMatchesPreflight(req.Root, req.Handle, priorTicketPtr); err != nil {
		r.refuse("ticket_changed", err.Error())
		return r
	}
	recheckView, recheckPresent, recheckReason, recheckErr := inspectTmuxPaneForRemove(req.Context, tmuxBackend, binding, oldPaneID, req.Handle, priorTicketPtr, req.Stop)
	if recheckErr != nil {
		r.refuse(recheckReason, recheckErr.Error())
		return r
	}
	if recheckPresent != panePresent || (panePresent && !sameDeadTmuxView(recheckView, deadView)) {
		r.refuse("seat_state_changed", fmt.Sprintf("pane %s state changed before seat removal; retry", oldPaneID))
		return r
	}

	// Retire leftover wake under the lease when --stop is set.
	if req.Stop && stopPlan != nil {
		stopWait := req.Wait
		if stopWait == 0 {
			stopWait = DefaultCloseStopWait
		}
		stopCtx, cancel := context.WithTimeout(req.Context, stopWait)
		defer cancel()
		checkState := func() error {
			cur, cErr := LoadBinding(req.Root)
			if cErr != nil || !reflect.DeepEqual(cur, binding) {
				return errors.New("launch binding changed during wake retirement")
			}
			if _, jp, je := loadOptionalJournal(req.Root); je != nil || jp {
				return errors.New("launch journal appeared during wake retirement")
			}
			return nil
		}
		_, wakeReason, wakeErr := stopPlan.Apply(stopCtx, stopTargets, checkState)
		r.Target.WakeState = stopTargets[0].WakeState
		if wakeErr != nil {
			if wakeReason == "" {
				wakeReason = "wake_retire_failed"
			}
			r.refuse(wakeReason, wakeErr.Error())
			return r
		}
	} else {
		if _, _, ok := preflightRemoveVacancyOrStop(req, binding, targetRes.OpaqueID, priorTicketPtr, &r); !ok {
			return r
		}
	}

	cand := buildSeatRemoveCandidateBinding(binding, req.Handle, targetRev)
	journal, err = newSeatRemoveJournal(req, binding, priorTicketPtr, targetRev, targetRes.OpaqueID)
	if err != nil {
		r.refuse("journal_build_failed", err.Error())
		return r
	}

	if panePresent {
		// Persist Phase: "intent" before dispatching kill-pane.
		if err := WriteJournal(req.Root, lease, journal); err != nil {
			r.refuse("journal_write_failed", err.Error())
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_remove_intent_written"); err != nil {
			r.refuse("crash_injected", err.Error())
			return r
		}
		journal.SeatOp.Dispatched = true
		if err := WriteJournal(req.Root, lease, journal); err != nil {
			r.refuse("journal_write_failed", err.Error())
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_remove_dispatched"); err != nil {
			r.refuse("crash_injected", err.Error())
			return r
		}
		if closeErr := tmuxBackend.closeDeadSeatPaneAllowEmptyGeneration(req.Context, deadView, req.Handle); closeErr != nil {
			var changed *seatPaneStateChangedError
			if errors.As(closeErr, &changed) {
				// Definite server-side refusal: zero mutation; clear intent cleanly.
				if clearErr := ClearJournal(req.Root, lease, journal); clearErr != nil {
					r.refuse("journal_clear_failed", clearErr.Error())
					return r
				}
				r.refuse("seat_state_changed", changed.Error())
				return r
			}
			r.refuse("seat_remove_unfinished", fmt.Sprintf("tmux did not confirm closing dead pane %s: %v; rerun amq launch seat remove --session %s --handle %s --dry-run", oldPaneID, closeErr, req.Session, req.Handle))
			return r
		}
		if moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(req.Context, binding, oldPaneID); absErr != nil || moved {
			if absErr == nil && moved {
				r.refuse("seat_leaf_moved", fmt.Sprintf("pane %s still exists outside its bound container after close", oldPaneID))
				return r
			}
			r.refuse("seat_remove_unfinished", fmt.Sprintf("could not confirm global absence of pane %s after close", oldPaneID))
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_remove_pane_closed"); err != nil {
			r.refuse("crash_injected", err.Error())
			return r
		}
	}

	// Persist Phase: "mutated" with CandidateBinding before retiring ticket and publishing binding.
	journal.Phase = JournalCreated
	journal.SeatOp.Phase = SeatOpPhaseMutated
	journal.SeatOp.CandidateBinding = &cand
	if err := WriteJournal(req.Root, lease, journal); err != nil {
		r.refuse("journal_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_remove_mutated"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	return commitRemoveSeatUnderLease(req, lease, journal, cand, priorTicketPtr, r)
}

func commitRemoveSeatUnderLease(req SeatRemoveRequest, lease *Lease, journal LaunchJournal, cand BindingRecord, priorTicket *ExecutionTicket, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	retired, retErr := RetireRemovedSeatTicket(req.Root, lease, op.Handle, priorTicket)
	if retErr != nil {
		reason := "ticket_remove_failed"
		if errors.Is(retErr, ErrTicketChanged) {
			reason = "ticket_changed"
		}
		r.refuse(reason, retErr.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_remove_ticket_retired"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	curBinding, bErr := LoadBinding(req.Root)
	if bErr != nil || (!reflect.DeepEqual(curBinding, op.Baseline) && !reflect.DeepEqual(curBinding, cand)) {
		r.refuse("binding_changed", "launch binding changed before seat removal commit")
		return r
	}
	if !reflect.DeepEqual(curBinding, cand) {
		if err := WriteBinding(req.Root, lease, cand); err != nil {
			r.refuse("binding_write_failed", err.Error())
			return r
		}
	}
	if err := callCrashHook(req.CrashHook, "seat_remove_binding_published"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	if err := ClearJournal(req.Root, lease, journal); err != nil {
		r.refuse("journal_clear_failed", err.Error())
		return r
	}

	r.Binding = "updated"
	r.Generation = op.TargetRevision
	r.Target.Ticket = "absent"
	if retired || priorTicket != nil {
		r.Target.Ticket = "removed"
	}
	r.Target.Conversation = "preserved"
	r.Target.Mailbox = "preserved"
	r.Outcome = "removed"
	r.Reason = "removed"
	r.ExitCode = 0
	r.ActionRequired = false
	r.Remedy = nil
	return r
}

func recoverRemoveSeatOp(req SeatRemoveRequest, journal LaunchJournal, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	r.setBackend(op.Baseline.Backend)
	r.Target.PreviousResource = op.OldResource
	r.SiblingsUntouched = siblingHandlesSorted(op.Baseline, op.Handle)

	curBinding, hasBinding, bErr := loadOptionalBinding(req.Root)
	if bErr != nil {
		r.refuse("binding_unreadable", bErr.Error())
		return r
	}
	if !hasBinding {
		r.refuse("binding_changed", "binding.json disappeared during interrupted seat removal")
		return r
	}
	r.setBindingGenerations(curBinding)
	if req.Generation != "" && req.Generation != curBinding.EffectiveGeneration() {
		r.refuse("generation_mismatch", "preview the current generation before resuming seat removal")
		return r
	}
	cand := buildSeatRemoveCandidateBinding(op.Baseline, op.Handle, op.TargetRevision)
	isBaseline := reflect.DeepEqual(curBinding, op.Baseline)
	isPublished := op.CandidateBinding != nil && reflect.DeepEqual(curBinding, *op.CandidateBinding)
	if !isBaseline && !isPublished {
		r.refuse("binding_changed", "binding.json does not match the recorded seat removal baseline or candidate")
		return r
	}

	// Independent caller guard across all baseline bound handles.
	allHandles := boundHandlesSorted(op.Baseline)
	if err := verifyCallerOutsideBoundSeats(req.Root, op.Baseline, allHandles); err != nil {
		r.refuse("caller_in_target_session", err.Error())
		return r
	}
	if req.CheckCaller != nil {
		if reason, rtErr := req.CheckCaller(req.Root, allHandles); rtErr != nil {
			if reason == "" {
				reason = "runtime_unverified"
			}
			r.refuse(reason, rtErr.Error())
			return r
		}
	}

	switch op.Baseline.Backend {
	case LauncherRex:
		return recoverRemoveRexSeatOp(req, journal, curBinding, cand, isPublished, r)
	case LauncherGhostty:
		return recoverRemoveGhosttySeatOp(req, journal, curBinding, cand, isPublished, r)
	case LauncherCMux:
		return recoverRemoveCmuxSeatOp(req, journal, curBinding, cand, isPublished, r)
	case LauncherTMux:
	default:
		r.refuse("seat_backend_unsupported", fmt.Sprintf("seat remove currently supports tmux, rex, ghostty, and cmux (bound backend is %s)", op.Baseline.Backend))
		return r
	}
	tmuxBackend, err := resolveTmuxSeatBackend(req.Backends, op.Baseline)
	if err != nil {
		r.refuse("backend_unverified", err.Error())
		return r
	}
	oldPaneID, ok := parseTmuxPaneResource(op.OldResource)
	if !ok {
		r.refuse("invalid_bound_resource", fmt.Sprintf("invalid old resource %q in seat remove journal", op.OldResource))
		return r
	}
	if err := verifyTmuxContainerForRemove(req.Context, tmuxBackend, op.Baseline); err != nil {
		r.refuse("layout_unverified", err.Error())
		return r
	}
	if err := verifySiblingsInContainerForRemove(req.Context, tmuxBackend, op.Baseline, op.Handle); err != nil {
		r.refuse("layout_unverified", err.Error())
		return r
	}

	// Row 1: Crash after WriteBinding published CandidateBinding and before ClearJournal.
	if isPublished {
		if moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(req.Context, op.Baseline, oldPaneID); absErr != nil || moved {
			if absErr == nil && moved {
				r.refuse("seat_leaf_moved", fmt.Sprintf("removed pane %s still exists outside its bound container", oldPaneID))
				return r
			}
			r.refuse("seat_remove_unfinished", fmt.Sprintf("could not verify removed pane %s absence", oldPaneID))
			return r
		}
		if err := verifyTicketMatchesOrAbsent(req.Root, op.Handle, op.PriorTicket); err != nil {
			r.refuse("ticket_changed", err.Error())
			return r
		}
		if req.DryRun {
			state, lErr := inspectLeaseLocked(req.Root)
			if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
				r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
				return r
			}
			r.Target.Ticket = "absent"
			if op.PriorTicket != nil {
				r.Target.Ticket = "removed"
			}
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_finish_published", "would_finish_published", 0, false
			return r
		}
		return finalizeRemoveSeatUnderLease(req, tmuxBackend, journal, *op.CandidateBinding, oldPaneID, true, nil, nil, r)
	}

	// Row 3: Crash after Phase: "intent".
	if op.Phase == SeatOpPhaseIntent {
		deadView, panePresent, pReason, pErr := inspectTmuxPaneForRemove(req.Context, tmuxBackend, op.Baseline, oldPaneID, op.Handle, op.PriorTicket, req.Stop)
		if pErr != nil {
			if pReason == "seat_leaf_moved" {
				r.refuse("seat_leaf_moved", pErr.Error())
				return r
			}
			r.refuse("seat_remove_unfinished", pErr.Error())
			return r
		}
		if panePresent {
			// Zero backend effect proven: OldResource is still unchanged in its bound container.
			if err := verifyTicketMatchesPreflight(req.Root, op.Handle, op.PriorTicket); err != nil {
				r.refuse("seat_rollback_conflict", err.Error())
				return r
			}
			if req.DryRun {
				state, lErr := inspectLeaseLocked(req.Root)
				if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
					r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
					return r
				}
				r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_rollback_clean", "would_rollback_clean", 0, false
				return r
			}
			return rollbackRemoveIntentUnderLease(req, tmuxBackend, journal, oldPaneID, deadView, r)
		}
		// Pane is globally absent during Phase: "intent".
		if !op.Dispatched {
			r.refuse("seat_remove_unfinished", fmt.Sprintf("pane %s vanished before seat remove dispatched; inspect state before retrying", oldPaneID))
			return r
		}
		// kill-pane was dispatched and succeeded before Phase: "mutated" was persisted.
		if reason, dErr := verifyHandleUndeclared(req.LoadConfig, op.Handle); dErr != nil {
			r.refuse(reason, dErr.Error())
			return r
		}
		if err := verifyTicketMatchesOrAbsent(req.Root, op.Handle, op.PriorTicket); err != nil {
			r.refuse("ticket_changed", err.Error())
			return r
		}
		if !verifyRemoveTicketHoldersStale(op.PriorTicket, op.Handle, req.Stop, &r) {
			return r
		}
		r.Target.StopSeam = "none"
		r.Target.StopState = "already_exited"
		r.Target.WakeState = "none"
		stopPlan, stopTargets, ok := preflightRemoveVacancyOrStop(req, op.Baseline, op.OldResource, op.PriorTicket, &r)
		if !ok {
			return r
		}
		if req.Stop && len(stopTargets) > 0 && stopTargets[0].StopState != "" {
			r.Target.StopState = stopTargets[0].StopState
		}
		if req.DryRun {
			state, lErr := inspectLeaseLocked(req.Root)
			if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
				r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
				return r
			}
			r.Target.Ticket = "absent"
			if op.PriorTicket != nil {
				r.Target.Ticket = "would_remove"
			}
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_finish_remove", "would_finish_remove", 0, false
			return r
		}
		return finalizeRemoveSeatUnderLease(req, tmuxBackend, journal, cand, oldPaneID, false, stopPlan, stopTargets, r)
	}

	// Row 7: Crash after Phase: "mutated" (OldResource globally absent, binding still Baseline).
	if moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(req.Context, op.Baseline, oldPaneID); absErr != nil || moved {
		if absErr == nil && moved {
			r.refuse("seat_leaf_moved", fmt.Sprintf("pane %s still exists outside its bound container", oldPaneID))
			return r
		}
		r.refuse("seat_remove_unfinished", fmt.Sprintf("could not confirm global absence of pane %s", oldPaneID))
		return r
	}
	if reason, dErr := verifyHandleUndeclared(req.LoadConfig, op.Handle); dErr != nil {
		r.refuse(reason, dErr.Error())
		return r
	}
	if err := verifyTicketMatchesOrAbsent(req.Root, op.Handle, op.PriorTicket); err != nil {
		r.refuse("ticket_changed", err.Error())
		return r
	}
	if !verifyRemoveTicketHoldersStale(op.PriorTicket, op.Handle, req.Stop, &r) {
		return r
	}
	r.Target.StopSeam = "none"
	r.Target.StopState = "already_exited"
	r.Target.WakeState = "none"
	stopPlan, stopTargets, ok := preflightRemoveVacancyOrStop(req, op.Baseline, op.OldResource, op.PriorTicket, &r)
	if !ok {
		return r
	}
	if req.Stop && len(stopTargets) > 0 && stopTargets[0].StopState != "" {
		r.Target.StopState = stopTargets[0].StopState
	}
	if req.DryRun {
		state, lErr := inspectLeaseLocked(req.Root)
		if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
			r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
			return r
		}
		r.Target.Ticket = "absent"
		if op.PriorTicket != nil {
			if _, hasT, _ := loadOptionalExecutionTicket(req.Root, op.Handle); hasT {
				r.Target.Ticket = "would_remove"
			} else {
				r.Target.Ticket = "removed"
			}
		}
		r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_finish_remove", "would_finish_remove", 0, false
		return r
	}
	return finalizeRemoveSeatUnderLease(req, tmuxBackend, journal, *op.CandidateBinding, oldPaneID, false, stopPlan, stopTargets, r)
}

func rollbackRemoveSeatRecoveryUnderLease(req SeatRemoveRequest, journal LaunchJournal, abortedDetail string, verify func(*SeatReplaceResult) bool, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	lease, err := AcquireLease(req.Root, op.TargetRevision, req.Admission)
	if err != nil {
		r.refuse(seatLeaseErrorReason(err), seatLeaseErrorRemedy(err))
		return r
	}
	defer func() {
		if relErr := lease.Release(); relErr != nil && r.ExitCode == 0 {
			r.refuse("lease_release_failed", relErr.Error())
		}
	}()
	if err := lease.LockHandles(boundHandlesSorted(op.Baseline)...); err != nil {
		r.refuse("handle_lock_unavailable", err.Error())
		return r
	}
	liveJournal, hasLiveJournal, jErr := loadOptionalJournal(req.Root)
	if jErr != nil || !hasLiveJournal || !reflect.DeepEqual(liveJournal, journal) {
		r.refuse("launch_journal_unresolved", "seat removal journal changed before lock acquisition")
		return r
	}
	liveBinding, bErr := LoadBinding(req.Root)
	if bErr != nil || !reflect.DeepEqual(liveBinding, op.Baseline) {
		r.refuse("binding_changed", "binding changed before seat remove rollback")
		return r
	}
	if req.Generation != "" && req.Generation != liveBinding.EffectiveGeneration() {
		r.refuse("generation_mismatch", "preview the current generation before rolling back")
		return r
	}
	if !verify(&r) {
		return r
	}
	if err := ClearJournal(req.Root, lease, liveJournal); err != nil {
		r.refuse("journal_clear_failed", err.Error())
		return r
	}
	r.refuse("seat_op_aborted_clean", abortedDetail)
	return r
}

func finalizeRemoveSeatRecoveryUnderLease(req SeatRemoveRequest, journal LaunchJournal, cand BindingRecord, expectPublished, writeMutatedIntent bool, stopPlan StopSeatPlan, stopTargets []LayoutCloseTarget, verify func(*SeatReplaceResult) bool, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	lease, err := AcquireLease(req.Root, op.TargetRevision, req.Admission)
	if err != nil {
		r.refuse(seatLeaseErrorReason(err), seatLeaseErrorRemedy(err))
		return r
	}
	defer func() {
		if relErr := lease.Release(); relErr != nil && r.ExitCode == 0 {
			r.refuse("lease_release_failed", relErr.Error())
		}
	}()
	if err := lease.LockHandles(boundHandlesSorted(op.Baseline)...); err != nil {
		r.refuse("handle_lock_unavailable", err.Error())
		return r
	}
	liveJournal, hasLiveJournal, jErr := loadOptionalJournal(req.Root)
	if jErr != nil || !hasLiveJournal || !reflect.DeepEqual(liveJournal, journal) {
		r.refuse("launch_journal_unresolved", "seat removal journal changed before lock acquisition")
		return r
	}
	curBinding, bErr := LoadBinding(req.Root)
	if bErr != nil {
		r.refuse("binding_unreadable", bErr.Error())
		return r
	}
	if expectPublished {
		if !reflect.DeepEqual(curBinding, cand) {
			r.refuse("binding_changed", "binding changed after seat removal publication")
			return r
		}
	} else if !reflect.DeepEqual(curBinding, op.Baseline) && !reflect.DeepEqual(curBinding, cand) {
		r.refuse("binding_changed", "binding changed before seat removal finalization")
		return r
	}
	if req.Generation != "" && req.Generation != curBinding.EffectiveGeneration() {
		r.refuse("generation_mismatch", "preview the current generation before finalizing seat removal")
		return r
	}
	if !verify(&r) {
		return r
	}
	if !expectPublished {
		// Pre-publication recovery MUST recheck declaration-first, target holder
		// staleness, and wake vacancy under the held lease before retiring any
		// ticket or publishing CandidateBinding.
		if reason, dErr := verifyHandleUndeclared(req.LoadConfig, op.Handle); dErr != nil {
			r.refuse(reason, dErr.Error())
			return r
		}
		if !verifyRemoveTicketHoldersStale(op.PriorTicket, op.Handle, req.Stop, &r) {
			return r
		}
		if req.Stop && stopPlan != nil {
			stopWait := req.Wait
			if stopWait == 0 {
				stopWait = DefaultCloseStopWait
			}
			stopCtx, cancel := context.WithTimeout(req.Context, stopWait)
			defer cancel()
			checkState := func() error {
				cur, cErr := LoadBinding(req.Root)
				if cErr != nil || !reflect.DeepEqual(cur, op.Baseline) {
					return errors.New("launch binding changed during wake retirement")
				}
				lj, hp, je := loadOptionalJournal(req.Root)
				if je != nil || !hp || !reflect.DeepEqual(lj, journal) {
					return errors.New("seat removal journal changed during wake retirement")
				}
				return nil
			}
			_, wakeReason, wakeErr := stopPlan.Apply(stopCtx, stopTargets, checkState)
			if len(stopTargets) > 0 {
				r.Target.WakeState = stopTargets[0].WakeState
			}
			if wakeErr != nil {
				if wakeReason == "" {
					wakeReason = "wake_retire_failed"
				}
				r.refuse(wakeReason, wakeErr.Error())
				return r
			}
		} else {
			if _, _, ok := preflightRemoveVacancyOrStop(req, op.Baseline, op.OldResource, op.PriorTicket, &r); !ok {
				return r
			}
		}
	}
	if writeMutatedIntent && op.Phase == SeatOpPhaseIntent {
		journal.Phase = JournalCreated
		journal.SeatOp.Phase = SeatOpPhaseMutated
		journal.SeatOp.CandidateBinding = &cand
		if err := WriteJournal(req.Root, lease, journal); err != nil {
			r.refuse("journal_write_failed", err.Error())
			return r
		}
	}
	return commitRemoveSeatUnderLease(req, lease, journal, cand, op.PriorTicket, r)
}

func rollbackRemoveIntentUnderLease(req SeatRemoveRequest, tmuxBackend *TmuxBackend, journal LaunchJournal, oldPaneID string, expectedView tmuxSeatView, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	return rollbackRemoveSeatRecoveryUnderLease(req, journal, "previous seat remove attempt made no backend mutation and the journal was cleared cleanly; rerun amq launch seat remove", func(r *SeatReplaceResult) bool {
		if err := verifyTmuxContainerForRemove(req.Context, tmuxBackend, op.Baseline); err != nil {
			r.refuse("layout_changed", err.Error())
			return false
		}
		if err := verifySiblingsInContainerForRemove(req.Context, tmuxBackend, op.Baseline, op.Handle); err != nil {
			r.refuse("layout_changed", err.Error())
			return false
		}
		curView, present, pReason, pErr := inspectTmuxPaneForRemove(req.Context, tmuxBackend, op.Baseline, oldPaneID, op.Handle, op.PriorTicket, req.Stop)
		if pErr != nil || !present || !sameDeadTmuxView(curView, expectedView) {
			if pReason == "seat_leaf_moved" {
				r.refuse("seat_leaf_moved", pErr.Error())
				return false
			}
			r.refuse("seat_remove_unfinished", "target pane state changed before clean rollback; rerun to inspect")
			return false
		}
		if err := verifyTicketMatchesPreflight(req.Root, op.Handle, op.PriorTicket); err != nil {
			r.refuse("seat_rollback_conflict", err.Error())
			return false
		}
		return true
	}, r)
}

func finalizeRemoveSeatUnderLease(req SeatRemoveRequest, tmuxBackend *TmuxBackend, journal LaunchJournal, cand BindingRecord, oldPaneID string, expectPublished bool, stopPlan StopSeatPlan, stopTargets []LayoutCloseTarget, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	return finalizeRemoveSeatRecoveryUnderLease(req, journal, cand, expectPublished, true, stopPlan, stopTargets, func(r *SeatReplaceResult) bool {
		if err := verifyTmuxContainerForRemove(req.Context, tmuxBackend, op.Baseline); err != nil {
			r.refuse("layout_changed", err.Error())
			return false
		}
		if err := verifySiblingsInContainerForRemove(req.Context, tmuxBackend, op.Baseline, op.Handle); err != nil {
			r.refuse("layout_changed", err.Error())
			return false
		}
		if moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(req.Context, op.Baseline, oldPaneID); absErr != nil || moved {
			if absErr == nil && moved {
				r.refuse("seat_leaf_moved", fmt.Sprintf("pane %s still exists outside its bound container", oldPaneID))
				return false
			}
			r.refuse("seat_remove_unfinished", fmt.Sprintf("could not confirm global absence of pane %s", oldPaneID))
			return false
		}
		return true
	}, r)
}

func verifyRemoveTicketHoldersStale(priorTicket *ExecutionTicket, handle string, stop bool, r *SeatReplaceResult) bool {
	if priorTicket == nil {
		return true
	}
	for _, holder := range priorTicket.seatProcesses() {
		state, why := InspectHolder(holder)
		if state == LeaseStale {
			continue
		}
		if state == LeaseValid {
			reason := "seat_live_or_unverified"
			if stop {
				reason = StopLiveSeatReason(priorTicket.Provider)
			}
			r.Target.StopSeam = "none"
			r.Target.StopState = "still_running"
			r.refuse(reason, fmt.Sprintf("seat %s pid %d process is still live (%s); exit it gracefully before running amq launch seat remove", handle, holder.PID, why))
			return false
		}
		r.Target.StopState = "unknown"
		r.refuse("seat_ownership_unverified", fmt.Sprintf("seat %s pid %d process state could not be verified (%s)", handle, holder.PID, why))
		return false
	}
	return true
}

type tmuxRemoveContainer struct {
	sessionID string
	windowID  string
}

// resolveTmuxRemoveContainer establishes the bound tmux container on the exact
// bound server generation: owned session, owned window, or (for current_window)
// the window containing Placement.Effective.LauncherPane. Fails closed whenever
// the container or launcher window cannot be positively established.
func resolveTmuxRemoveContainer(ctx context.Context, b *TmuxBackend, binding BindingRecord) (tmuxRemoveContainer, error) {
	if err := b.validateBindingContext(binding); err != nil {
		return tmuxRemoveContainer{}, err
	}
	wantEpoch, wantStarted := parseTmuxEpoch(binding), tmuxServerStart(binding)
	if !positiveTmuxNumber(wantEpoch) || !positiveTmuxNumber(wantStarted) {
		return tmuxRemoveContainer{}, errOwnedPaneIdentityUnavailable
	}
	if sessionID, _, err := parseTmuxSessionResource(binding); err == nil {
		return tmuxRemoveContainer{sessionID: sessionID}, nil
	}
	if winID, ok := parseTmuxWindowOwned(binding); ok {
		return tmuxRemoveContainer{windowID: winID}, nil
	}
	launcher := strings.TrimSpace(binding.Placement.Effective.LauncherPane)
	if launcher == "" {
		return tmuxRemoveContainer{}, errors.New("tmux binding has no bound session, owned window, or launcher pane")
	}
	lv, err := b.paneInspection(ctx, launcher)
	if err != nil {
		return tmuxRemoveContainer{}, fmt.Errorf("cannot resolve launcher pane %s window: %w", launcher, err)
	}
	if lv.pane != launcher || strconv.Itoa(lv.serverPID) != wantEpoch || lv.epoch != wantStarted || !tmuxObjectID(lv.window, '@') {
		return tmuxRemoveContainer{}, fmt.Errorf("launcher pane %s does not belong to the bound tmux server generation", launcher)
	}
	return tmuxRemoveContainer{windowID: lv.window}, nil
}

// verifySiblingsInContainerForRemove verifies every surviving sibling pane
// belongs to the exact bound server generation, layout nonce, handle, AND
// bound session/window container (never trusting global pane ID alone).
func verifySiblingsInContainerForRemove(ctx context.Context, b *TmuxBackend, binding BindingRecord, targetHandle string) error {
	siblings := siblingHandlesSorted(binding, targetHandle)
	if len(siblings) == 0 {
		return nil
	}
	container, err := resolveTmuxRemoveContainer(ctx, b, binding)
	if err != nil {
		return err
	}
	wantEpoch, wantStarted := parseTmuxEpoch(binding), tmuxServerStart(binding)
	paneByHandle := make(map[string]string, len(siblings))
	for _, res := range binding.Resources.Resources {
		if res.Agent == "" || res.Agent == targetHandle {
			continue
		}
		pane, ok := parseTmuxPaneResource(res.OpaqueID)
		if !ok {
			return fmt.Errorf("sibling %s has invalid bound tmux resource %q", res.Agent, res.OpaqueID)
		}
		paneByHandle[res.Agent] = pane
	}
	for _, h := range siblings {
		pane := paneByHandle[h]
		pv, err := b.paneInspection(ctx, pane)
		if err != nil {
			return fmt.Errorf("surviving sibling %s pane %s is missing or unreadable: %w", h, pane, err)
		}
		if pv.pane != pane || pv.handle != h || pv.layout != binding.LaunchNonce ||
			strconv.Itoa(pv.serverPID) != wantEpoch || pv.epoch != wantStarted {
			return fmt.Errorf("surviving sibling %s pane %s no longer matches bound layout or server generation", h, pane)
		}
		if container.sessionID != "" && pv.session != container.sessionID {
			return fmt.Errorf("surviving sibling %s pane %s moved outside bound tmux session %s (now in %s)", h, pane, container.sessionID, pv.session)
		}
		if container.windowID != "" && pv.window != container.windowID {
			return fmt.Errorf("surviving sibling %s pane %s moved outside bound tmux window %s (now in %s)", h, pane, container.windowID, pv.window)
		}
	}
	return nil
}

func verifyHandleUndeclared(loadConfig func() (ProjectConfig, error), handle string) (string, error) {
	if loadConfig == nil {
		return "declaration_unverified", errors.New("cannot read .amq/launch.json; remove requires a readable declaration")
	}
	cfg, err := loadConfig()
	if err != nil {
		return "declaration_unverified", fmt.Errorf("cannot validate .amq/launch.json before seat remove: %w", err)
	}
	if slices.ContainsFunc(cfg.Agents, func(a ProjectAgentConfig) bool { return a.Handle == handle }) {
		return "seat_still_declared", fmt.Errorf("handle %s is still declared in .amq/launch.json; remove it from .amq/launch.json first, then rerun amq launch seat remove", handle)
	}
	return "", nil
}

func resolveTmuxSeatBackend(backends map[string]Backend, binding BindingRecord) (*TmuxBackend, error) {
	tmuxBackend, ok := backends[LauncherTMux].(*TmuxBackend)
	if !ok || tmuxBackend == nil {
		return nil, errors.New("tmux backend is unavailable")
	}
	if err := tmuxBackend.validateBindingContext(binding); err != nil {
		return nil, err
	}
	return tmuxBackend, nil
}

func verifyTmuxContainerForRemove(ctx context.Context, b *TmuxBackend, binding BindingRecord) error {
	if err := b.validateBindingContext(binding); err != nil {
		return err
	}
	if sessionID, sessionName, err := parseTmuxSessionResource(binding); err == nil {
		return b.validateJoinSession(ctx, binding, sessionID, sessionName)
	}
	_, err := resolveTmuxRemoveContainer(ctx, b, binding)
	return err
}

func inspectTmuxPaneForRemove(ctx context.Context, b *TmuxBackend, binding BindingRecord, paneID, handle string, priorTicket *ExecutionTicket, stop bool) (tmuxSeatView, bool, string, error) {
	pv, pErr := b.paneInspection(ctx, paneID)
	if pErr != nil {
		if !tmuxTargetMissing(pErr) {
			return tmuxSeatView{}, false, "seat_ownership_unverified", fmt.Errorf("cannot inspect pane %s: %w", paneID, pErr)
		}
		moved, absErr := b.verifyPaneAbsentGlobally(ctx, binding, paneID)
		if absErr != nil {
			return tmuxSeatView{}, false, "seat_ownership_unverified", fmt.Errorf("cannot verify pane %s absence: %w", paneID, absErr)
		}
		if moved {
			return tmuxSeatView{}, false, "seat_leaf_moved", fmt.Errorf("pane %s for %s is still live outside its bound container", paneID, handle)
		}
		return tmuxSeatView{}, false, "", nil
	}

	wantEpoch, wantStarted := parseTmuxEpoch(binding), tmuxServerStart(binding)
	if !positiveTmuxNumber(wantEpoch) || !positiveTmuxNumber(wantStarted) || strconv.Itoa(pv.serverPID) != wantEpoch || pv.epoch != wantStarted {
		return tmuxSeatView{}, false, "seat_ownership_unverified", fmt.Errorf("pane %s does not belong to the bound tmux server generation", paneID)
	}
	container, cErr := resolveTmuxRemoveContainer(ctx, b, binding)
	if cErr != nil {
		return tmuxSeatView{}, false, "layout_unverified", cErr
	}
	if container.sessionID != "" && pv.session != container.sessionID {
		return tmuxSeatView{}, false, "seat_leaf_moved", fmt.Errorf("pane %s moved outside bound tmux session %s (now in %s)", paneID, container.sessionID, pv.session)
	}
	if container.windowID != "" && pv.window != container.windowID {
		return tmuxSeatView{}, false, "seat_leaf_moved", fmt.Errorf("pane %s moved outside bound tmux window %s (now in %s)", paneID, container.windowID, pv.window)
	}
	if pv.handle != handle || pv.layout != binding.LaunchNonce {
		return tmuxSeatView{}, false, "seat_ownership_unverified", fmt.Errorf("pane %s markers do not match handle %s and layout generation", paneID, handle)
	}
	if priorTicket != nil && pv.generation != "" && priorTicket.TmuxPane != nil && pv.generation != priorTicket.LaunchNonce {
		return tmuxSeatView{}, false, "seat_ownership_unverified", fmt.Errorf("pane %s generation %s differs from execution ticket %s", paneID, pv.generation, priorTicket.LaunchNonce)
	}
	if !pv.dead {
		reason := "seat_live_or_unverified"
		if stop && priorTicket != nil {
			reason = StopLiveSeatReason(priorTicket.Provider)
		}
		return tmuxSeatView{}, false, reason, fmt.Errorf("seat %s in pane %s is still live; exit it gracefully before running amq launch seat remove", handle, paneID)
	}
	return pv, true, "", nil
}

func sameDeadTmuxView(a, b tmuxSeatView) bool {
	return a.dead && b.dead &&
		a.session == b.session &&
		a.window == b.window &&
		a.pane == b.pane &&
		a.handle == b.handle &&
		a.layout == b.layout &&
		a.generation == b.generation &&
		a.serverPID == b.serverPID &&
		a.epoch == b.epoch &&
		a.deadTime == b.deadTime
}

func verifyTicketMatchesPreflight(root *fsq.DeliveryRoot, handle string, expected *ExecutionTicket) error {
	current, present, err := loadOptionalExecutionTicket(root, handle)
	if err != nil {
		return err
	}
	if expected == nil {
		if present {
			return fmt.Errorf("unexpected execution ticket appeared for %s", handle)
		}
		return nil
	}
	if !present {
		return fmt.Errorf("execution ticket for %s disappeared before removal", handle)
	}
	if !removedSeatTicketMatches(current, *expected) {
		return fmt.Errorf("execution ticket for %s changed before removal", handle)
	}
	return nil
}

func verifyTicketMatchesOrAbsent(root *fsq.DeliveryRoot, handle string, expected *ExecutionTicket) error {
	current, present, err := loadOptionalExecutionTicket(root, handle)
	if err != nil {
		return err
	}
	if !present {
		return nil
	}
	if expected == nil {
		return fmt.Errorf("unexpected execution ticket appeared for %s", handle)
	}
	if !removedSeatTicketMatches(current, *expected) {
		return fmt.Errorf("execution ticket for %s drifted during recovery", handle)
	}
	return nil
}

func preflightRemoveVacancyOrStop(req SeatRemoveRequest, baseline BindingRecord, resource string, priorTicket *ExecutionTicket, r *SeatReplaceResult) (StopSeatPlan, []LayoutCloseTarget, bool) {
	adapterReq := SeatReplaceRequest{
		Context:           req.Context,
		ProjectRoot:       req.ProjectRoot,
		Session:           req.Session,
		Handle:            req.Handle,
		Root:              req.Root,
		Admission:         req.Admission,
		DryRun:            req.DryRun,
		Stop:              req.Stop,
		Wait:              req.Wait,
		CheckTargetVacant: req.CheckTargetVacant,
		PlanStopSeats:     req.PlanStopSeats,
		CheckSeatRuntime:  req.CheckSeatRuntime,
	}
	return preflightTargetVacancyOrStop(adapterReq, baseline, req.Handle, resource, priorTicket, r)
}
