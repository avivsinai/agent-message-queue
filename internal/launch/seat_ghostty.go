package launch

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func resolveGhosttySeatBackend(backends map[string]Backend) (*GhosttyBackend, error) {
	ghosttyBackend, ok := backends[LauncherGhostty].(*GhosttyBackend)
	if !ok || ghosttyBackend == nil {
		return nil, errors.New("ghostty backend is unavailable")
	}
	return ghosttyBackend, nil
}

func ghosttyBoundTerminalsChecked(binding BindingRecord) ([]string, error) {
	seenIDs := make(map[string]struct{})
	seenHandles := make(map[string]struct{})
	var ids []string
	for _, res := range binding.Resources.Resources {
		if res.Agent == "" {
			continue
		}
		if _, dup := seenHandles[res.Agent]; dup {
			return nil, fmt.Errorf("duplicate bound ghostty handle %s", res.Agent)
		}
		seenHandles[res.Agent] = struct{}{}
		id, err := parseGhosttyTerminalResource(res.OpaqueID)
		if err != nil {
			return nil, fmt.Errorf("invalid ghostty terminal identity %q for %s: %w", res.OpaqueID, res.Agent, err)
		}
		if _, dup := seenIDs[id]; dup {
			return nil, fmt.Errorf("duplicate bound ghostty terminal %s", id)
		}
		seenIDs[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, errors.New("ghostty binding has no bound terminals")
	}
	return ids, nil
}

func ghosttySiblingTerminals(binding BindingRecord, targetHandle string) ([]string, error) {
	seen := make(map[string]struct{})
	var ids []string
	for _, res := range binding.Resources.Resources {
		if res.Agent == "" || res.Agent == targetHandle {
			continue
		}
		id, err := parseGhosttyTerminalResource(res.OpaqueID)
		if err != nil {
			return nil, fmt.Errorf("invalid ghostty sibling terminal identity %q for %s: %w", res.OpaqueID, res.Agent, err)
		}
		if _, dup := seen[id]; dup {
			return nil, fmt.Errorf("duplicate ghostty sibling terminal %s", id)
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids, nil
}

func buildGhosttySeatCandidateBinding(baseline BindingRecord, handle, targetRev, newTermID string) BindingRecord {
	cand := baseline
	cand.Revision = targetRev
	updated := make([]ResourceIdentity, len(baseline.Resources.Resources))
	normalized := strings.ToUpper(strings.TrimSpace(newTermID))
	for i, res := range baseline.Resources.Resources {
		if res.Agent == handle {
			res.OpaqueID = ghosttyTerminalPrefix + normalized
		}
		updated[i] = res
	}
	cand.Resources = ResourceIdentitySet{Version: baseline.Resources.Version, Resources: updated}
	return cand
}

func verifyGhosttySeatContext(ctx context.Context, b *GhosttyBackend, binding BindingRecord) (string, string, error) {
	if err := b.validateBindingContext(binding); err != nil {
		return "", "", err
	}
	windowID, nonce, err := parseGhosttyWindowResource(binding)
	if err != nil {
		return "", "", err
	}
	if nonce != binding.LaunchNonce {
		return "", "", errors.New("ghostty window nonce differs from binding")
	}
	generation := closeGeneration(binding)
	live, genErr := b.run(ctx, "app-generation")
	if err := verifyCloseGeneration(generation, live, genErr); err != nil {
		return "", "", err
	}
	return windowID, generation, nil
}

func inspectGhosttyWindowInventory(ctx context.Context, b *GhosttyBackend, windowID string) (bool, []string, error) {
	windows, err := b.listWindowIDs(ctx)
	if err != nil {
		return false, nil, err
	}
	if !slices.Contains(windows, windowID) {
		return false, nil, nil
	}
	ids, err := b.windowTerminals(ctx, windowID)
	if err != nil {
		return false, nil, err
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			return false, nil, fmt.Errorf("duplicate ghostty terminal %s in window %s", id, windowID)
		}
		seen[id] = struct{}{}
	}
	return true, ids, nil
}

func verifyGhosttyTargetPaneVacant(ctx context.Context, b *GhosttyBackend, termID, handle string, priorTicket *ExecutionTicket, stop bool, r *SeatReplaceResult) bool {
	if err := b.verifyPaneIdle(ctx, handle, termID); err != nil {
		reason := "seat_live_or_unverified"
		if stop {
			provider := ""
			if priorTicket != nil {
				provider = priorTicket.Provider
			}
			reason = StopLiveSeatReason(provider)
		}
		r.Target.StopSeam = "none"
		r.Target.StopState = "still_running"
		r.refuse(reason, fmt.Sprintf("ghostty terminal %s for %s is not idle (%v); exit the program in that pane before retrying", termID, handle, err))
		return false
	}
	return true
}

func closeGhosttyVacantTerminal(ctx context.Context, b *GhosttyBackend, windowID, generation, termID, handle string) error {
	if err := b.verifyPaneIdle(ctx, handle, termID); err != nil {
		return err
	}
	live, genErr := b.run(ctx, "app-generation")
	if err := verifyCloseGeneration(generation, live, genErr); err != nil {
		return err
	}
	_, err := b.run(ctx, "close-terminal", termID, windowID, generation)
	return err
}

// replaceGhosttySeat executes `amq launch seat replace` on a Ghostty managed layout.
func replaceGhosttySeat(req SeatReplaceRequest, binding BindingRecord, r SeatReplaceResult) SeatReplaceResult {
	if req.AbandonFailed {
		r.refuse("no_failed_replace_to_abandon", fmt.Sprintf("no unresolved failed seat replacement exists for %s", req.Handle))
		return r
	}
	ghosttyBackend, err := resolveGhosttySeatBackend(req.Backends)
	if err != nil {
		r.refuse("backend_unsupported", err.Error())
		return r
	}

	targetRes, count := findBoundResource(binding, req.Handle)
	if count != 1 {
		r.refuse("seat_not_bound", fmt.Sprintf("handle %s is not bound in session %s", req.Handle, req.Session))
		return r
	}
	r.Target.PreviousResource = targetRes.OpaqueID
	r.Target.Resource = targetRes.OpaqueID
	oldTermID, err := parseGhosttyTerminalResource(targetRes.OpaqueID)
	if err != nil {
		r.refuse("invalid_bound_resource", fmt.Sprintf("bound resource %q for %s is not a ghostty terminal", targetRes.OpaqueID, req.Handle))
		return r
	}

	// Independent caller guard across all bound seats.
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

	if other, uErr := unresolvedFreshSeatReplace(req.Root, binding, req.Handle); uErr != nil {
		r.refuse("ticket_unverified", uErr.Error())
		return r
	} else if other != "" {
		r.refuse("seat_replace_unresolved", fmt.Sprintf("unresolved seat replace for %s; rerun amq launch seat replace --session %s --handle %s", other, req.Session, other))
		return r
	}

	// Load and validate prior ticket (when present).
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
			r.refuse("ticket_acquisition_in_progress", fmt.Sprintf("codex pre-spawn acquisition for %s is not acknowledged; resolve it before replacing", req.Handle))
			return r
		}
		if !verifyRemoveTicketHoldersStale(&priorTicket, req.Handle, req.Stop, &r) {
			return r
		}
		pt := priorTicket
		priorTicketPtr = &pt
	}

	// Verify Ghostty context, app-generation, window inventory, and target terminal.
	windowID, _, ctxErr := verifyGhosttySeatContext(req.Context, ghosttyBackend, binding)
	if ctxErr != nil {
		r.refuse("backend_unverified", ctxErr.Error())
		return r
	}
	boundTerms, err := ghosttyBoundTerminalsChecked(binding)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	siblingTerms, err := ghosttySiblingTerminals(binding, req.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	hasWin, liveTerms, invErr := inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
	if invErr != nil {
		r.refuse("layout_unverified", invErr.Error())
		return r
	}

	panePresent := false
	switch {
	case hasWin && sameStringSet(liveTerms, boundTerms):
		panePresent = true
		if !verifyGhosttyTargetPaneVacant(req.Context, ghosttyBackend, oldTermID, req.Handle, priorTicketPtr, req.Stop, &r) {
			return r
		}
	default:
		liveCount, cntErr := ghosttyBackend.countLiveTerminals(req.Context, []string{oldTermID})
		if cntErr != nil {
			r.refuse("layout_unverified", fmt.Sprintf("cannot verify global absence of ghostty terminal %s: %v", oldTermID, cntErr))
			return r
		}
		switch {
		case liveCount > 0:
			r.refuse("seat_leaf_moved", fmt.Sprintf("ghostty terminal %s for %s moved outside its bound window %s", oldTermID, req.Handle, windowID))
			return r
		case hasWin && len(siblingTerms) > 0 && sameStringSet(liveTerms, siblingTerms):
			panePresent = false
		case !hasWin && len(siblingTerms) == 0:
			r.refuse("seat_terminal_absent", fmt.Sprintf("ghostty window %s for sole seat %s is absent; run amq launch or amq launch close", windowID, req.Handle))
			return r
		default:
			r.refuse("layout_unverified", fmt.Sprintf("bound ghostty window %s terminal inventory differs from binding", windowID))
			return r
		}
	}

	// Build fresh plan and verify session-scoped declaration trust before locking.
	seatNonce, err := generateNonce()
	if err != nil {
		r.refuse("internal_error", err.Error())
		return r
	}
	targetRev, err := generateNonce()
	if err != nil {
		r.refuse("internal_error", err.Error())
		return r
	}
	amqExecutable, err := resolveLaunchAMQExecutable(req.AMQPath, req.ProjectRoot)
	if err != nil {
		r.refuse("amq_executable_unverified", err.Error())
		return r
	}
	allFreshPlan, targetPlanned, freshDigest, authSnapshot, planReason, planErr := buildSeatReplaceFreshPlan(req, req.Config, amqExecutable, seatNonce)
	if planErr != nil {
		if planReason == "" {
			planReason = "seat_plan_failed"
		}
		r.refuse(planReason, planErr.Error())
		return r
	}
	r.TrustDigest = freshDigest
	r.Warning = targetPlanned.plan.SeatStatusWarning
	r.Target.ConversationDisposition = "fresh"
	if req.KeepConversation {
		r.Target.ConversationDisposition = string(DispositionResumed)
		if priorTicketPtr == nil {
			r.refuse("ticket_unverified", "a previous execution ticket is required to compare a resumed seat")
			return r
		}
		req.KeepConversationPrevious = priorTicketPtr
		if err := validateKeepConversationPreflight(&req, *priorTicketPtr, targetPlanned); err != nil {
			r.refuse("keep_conversation_requires_model_only", err.Error())
			return r
		}
	}

	trusted, trustReason, trustErr := ensureSeatReplaceTrust(req, allFreshPlan, freshDigest, amqExecutable, seatNonce, &r)
	if trustErr != nil {
		r.refuse(trustReason, trustErr.Error())
		return r
	}
	if !trusted {
		r.refuse("untrusted_config_digest", "the launch plan requires local trust confirmation: run amq launch seat replace from a terminal and confirm it")
		return r
	}

	r.Target.StopSeam = "none"
	r.Target.StopState = "already_exited"
	r.Target.WakeState = "none"
	stopPlan, stopTargets, ok := preflightTargetVacancyOrStop(req, binding, req.Handle, targetRes.OpaqueID, priorTicketPtr, &r)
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
		if !panePresent {
			r.Target.Resource = ""
		}
		r.Outcome = "would_replace"
		r.Reason = "would_replace"
		r.ExitCode = 0
		r.ActionRequired = false
		r.Remedy = nil
		return r
	}

	// Acquire session lease and sorted handle locks across all bound handles.
	lease, err := acquireLeaseWithPreflight(req.Root, seatNonce, req.Preflight, req.admission())
	if err != nil {
		r.refuse(seatLeaseErrorReason(err), seatLeaseErrorRemedy(err))
		return r
	}
	leaseReleased := false
	defer func() {
		if !leaseReleased {
			if relErr := lease.Release(); relErr != nil && r.ExitCode == 0 {
				r.refuse("lease_release_failed", relErr.Error())
			}
		}
	}()
	if err := lease.LockHandles(allHandles...); err != nil {
		r.refuse("handle_lock_unavailable", err.Error())
		return r
	}

	// Revalidate under held lease before any mutation.
	if _, jPresent, jErr := loadOptionalJournal(req.Root); jErr != nil || jPresent {
		r.refuse("launch_journal_unresolved", "a competing launch journal appeared before mutation")
		return r
	}
	liveBinding, bErr := LoadBinding(req.Root)
	if bErr != nil || !reflect.DeepEqual(liveBinding, binding) {
		r.refuse("binding_changed", "launch binding changed before seat replacement")
		return r
	}
	if req.Generation != "" && req.Generation != liveBinding.EffectiveGeneration() {
		r.refuse("generation_mismatch", "preview the current generation before replacing the seat")
		return r
	}
	if other, uErr := unresolvedFreshSeatReplace(req.Root, binding, ""); uErr != nil || other != "" {
		r.refuse("seat_replace_unresolved", "a competing seat replacement appeared before mutation")
		return r
	}
	if err := verifyTicketMatchesPreflight(req.Root, req.Handle, priorTicketPtr); err != nil {
		r.refuse("ticket_changed", err.Error())
		return r
	}
	reloadedCfg, targetPlanned, reloadedAMQ, authReason, authErr := reloadAndVerifySeatAuth(req, seatNonce, freshDigest, authSnapshot, &r)
	if authErr != nil {
		r.refuse(authReason, authErr.Error())
		return r
	}
	r.SeatGeneration = seatNonce

	// Re-verify Ghostty context, app-generation, window inventory, and target pane under lease.
	var generation string
	windowID, generation, ctxErr = verifyGhosttySeatContext(req.Context, ghosttyBackend, binding)
	if ctxErr != nil {
		r.refuse("layout_changed", ctxErr.Error())
		return r
	}
	hasWin, liveTerms, invErr = inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
	if invErr != nil {
		r.refuse("layout_changed", invErr.Error())
		return r
	}
	if panePresent {
		if !hasWin || !sameStringSet(liveTerms, boundTerms) {
			r.refuse("layout_changed", fmt.Sprintf("bound ghostty window %s changed before seat replacement", windowID))
			return r
		}
		if !verifyGhosttyTargetPaneVacant(req.Context, ghosttyBackend, oldTermID, req.Handle, priorTicketPtr, req.Stop, &r) {
			return r
		}
	} else {
		liveCount, cntErr := ghosttyBackend.countLiveTerminals(req.Context, []string{oldTermID})
		if cntErr != nil || liveCount > 0 || !hasWin || !sameStringSet(liveTerms, siblingTerms) {
			r.refuse("layout_changed", fmt.Sprintf("bound ghostty window %s changed before absent-pane replacement", windowID))
			return r
		}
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
		if _, _, ok := preflightTargetVacancyOrStop(req, binding, req.Handle, targetRes.OpaqueID, priorTicketPtr, &r); !ok {
			return r
		}
	}

	reconcileReq := ReconcileRequest{
		Context:          req.Context,
		ProjectRoot:      req.ProjectRoot,
		Session:          req.Session,
		AMQPath:          reloadedAMQ,
		Root:             req.Root,
		Admission:        req.admission(),
		AdmissionSource:  req.AdmissionSource,
		Config:           reloadedCfg,
		Adapters:         req.Adapters,
		ExecutionOptions: req.ExecutionOptions,
		CallerContext:    req.CallerContext,
		AllowExternalCwd: req.AllowExternalCwd,
	}
	replacementTicket, err := plannedExecutionTicket(reconcileReq, targetPlanned, reloadedAMQ, LauncherGhostty, binding.Profile)
	if err != nil {
		r.refuse("ticket_build_failed", err.Error())
		return r
	}
	line := agentCommand(CreateRequest{Root: req.Root, AMQPath: reloadedAMQ, ProjectRoot: req.ProjectRoot, Session: req.Session}, targetPlanned.plan)

	// Snapshot prior conversation and ticket, then persist Phase: "intent".
	priorConv, hasPriorConv, convErr := loadOptionalConversation(req.Root, req.Handle)
	if convErr != nil {
		r.refuse("conversation_unreadable", convErr.Error())
		return r
	}
	var priorConvCopy *ConversationRecord
	if hasPriorConv {
		c := priorConv
		priorConvCopy = &c
	}
	journal, err := newPathBSeatOpJournal(req, binding, priorTicketPtr, priorConvCopy, seatNonce, targetRev, targetRes.OpaqueID, freshDigest)
	if err != nil {
		r.refuse("journal_build_failed", err.Error())
		return r
	}
	if err := WriteJournal(req.Root, lease, journal); err != nil {
		r.refuse("journal_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_ghostty_intent_written"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	pendingConv := targetPlanned.record
	var newTermID string
	if panePresent {
		newTermID = oldTermID
		cand := buildGhosttySeatCandidateBinding(binding, req.Handle, targetRev, newTermID)
		journal.Phase = JournalCreated
		journal.SeatOp.Phase = SeatOpPhaseMutated
		journal.SeatOp.NewResource = ghosttyTerminalPrefix + newTermID
		journal.SeatOp.CandidateBinding = &cand
		journal.SeatOp.Dispatched = false
		if err := WriteJournal(req.Root, lease, journal); err != nil {
			r.refuse("journal_write_failed", err.Error())
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_ghostty_mutated"); err != nil {
			r.refuse("crash_injected", err.Error())
			return r
		}
		if err := writeReplacementConversation(req, lease, pendingConv); err != nil {
			r.refuse("conversation_write_failed", err.Error())
			return r
		}
		replacementTicket.GhosttySeat = &ghosttyExecution{Layout: binding.LaunchNonce, Terminal: newTermID}
		if err := WriteExecutionTicket(req.Root, lease, replacementTicket); err != nil {
			r.refuse("ticket_write_failed", err.Error())
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_ghostty_ticket_staged"); err != nil {
			r.refuse("crash_injected", err.Error())
			return r
		}

		// Final pre-dispatch recheck before sending keys into the idle pane.
		if _, _, cErr := verifyGhosttySeatContext(req.Context, ghosttyBackend, binding); cErr != nil {
			if rbErr := rollbackGhosttyPreDispatch(req.Root, lease, journal); rbErr != nil {
				r.refuse("seat_rollback_conflict", rbErr.Error())
				return r
			}
			r.refuse("layout_changed", cErr.Error())
			return r
		}
		hasWinNow, liveNow, iErr := inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
		if iErr != nil || !hasWinNow || !sameStringSet(liveNow, boundTerms) {
			if rbErr := rollbackGhosttyPreDispatch(req.Root, lease, journal); rbErr != nil {
				r.refuse("seat_rollback_conflict", rbErr.Error())
				return r
			}
			r.refuse("layout_changed", fmt.Sprintf("bound ghostty window %s changed before dispatching replacement command", windowID))
			return r
		}
		if err := ghosttyBackend.verifyPaneIdle(req.Context, req.Handle, newTermID); err != nil {
			if rbErr := rollbackGhosttyPreDispatch(req.Root, lease, journal); rbErr != nil {
				r.refuse("seat_rollback_conflict", rbErr.Error())
				return r
			}
			r.refuse("seat_state_changed", fmt.Sprintf("ghostty terminal %s is no longer idle (%v)", newTermID, err))
			return r
		}

		if !writeSeatReplaceTrust(req, &r) {
			return r
		}
		journal.SeatOp.Dispatched = true
		if err := WriteJournal(req.Root, lease, journal); err != nil {
			r.refuse("journal_write_failed", err.Error())
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_ghostty_dispatched"); err != nil {
			r.refuse("crash_injected", err.Error())
			return r
		}
		if _, _, cErr := verifyGhosttySeatContext(req.Context, ghosttyBackend, binding); cErr != nil {
			r.Target.Resource = journal.SeatOp.NewResource
			r.refuse("seat_replace_indeterminate", fmt.Sprintf("ghostty context changed before dispatching command to %s: %v", newTermID, cErr))
			return r
		}
		hasWinNow, liveNow, iErr = inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
		if iErr != nil || !hasWinNow || !sameStringSet(liveNow, boundTerms) {
			r.Target.Resource = journal.SeatOp.NewResource
			r.refuse("seat_replace_indeterminate", fmt.Sprintf("bound ghostty window %s changed before dispatching command to %s", windowID, newTermID))
			return r
		}
		if err := ghosttyBackend.verifyPaneIdle(req.Context, req.Handle, newTermID); err != nil {
			r.Target.Resource = journal.SeatOp.NewResource
			r.refuse("seat_replace_indeterminate", fmt.Sprintf("ghostty terminal %s became busy before dispatching command (%v); inspect terminal %s and rerun amq launch seat replace", newTermID, err, newTermID))
			return r
		}
		if _, err := ghosttyBackend.run(req.Context, "send-control-c", newTermID); err != nil {
			r.refuse("seat_replace_indeterminate", fmt.Sprintf("ghostty failed to clear line in terminal %s: %v", newTermID, err))
			return r
		}
		if _, err := ghosttyBackend.run(req.Context, "input-text", newTermID, line); err != nil {
			r.refuse("seat_replace_indeterminate", fmt.Sprintf("ghostty failed to send command to terminal %s: %v", newTermID, err))
			return r
		}
		if _, err := ghosttyBackend.run(req.Context, "send-key-enter", newTermID); err != nil {
			r.refuse("seat_replace_indeterminate", fmt.Sprintf("ghostty failed to submit command in terminal %s: %v", newTermID, err))
			return r
		}
	} else {
		if !writeSeatReplaceTrust(req, &r) {
			return r
		}
		journal.SeatOp.Dispatched = true
		if err := WriteJournal(req.Root, lease, journal); err != nil {
			r.refuse("journal_write_failed", err.Error())
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_ghostty_dispatched"); err != nil {
			r.refuse("crash_injected", err.Error())
			return r
		}
		parent, direction, targetErr := ghosttyBackend.ghosttySeatSplitTarget(allFreshPlan, binding, req.Handle, liveTerms)
		if targetErr != nil {
			r.refuse("seat_replace_indeterminate", fmt.Sprintf("ghostty replacement split target: %v", targetErr))
			return r
		}
		splitRaw, splitErr := ghosttyBackend.run(req.Context, "split", parent, targetPlanned.plan.Cwd, direction)
		if splitErr != nil {
			r.refuse("seat_replace_indeterminate", fmt.Sprintf("ghostty did not confirm creating replacement split: %v; rerun amq launch seat replace --session %s --handle %s --dry-run", splitErr, req.Session, req.Handle))
			return r
		}
		parsedID, parseErr := parseGhosttyTerminalID(splitRaw)
		if parseErr != nil || slices.Contains(boundTerms, parsedID) || slices.Contains(siblingTerms, parsedID) {
			r.refuse("seat_replace_indeterminate", fmt.Sprintf("ghostty split did not return a distinct replacement terminal (%q)", strings.TrimSpace(splitRaw)))
			return r
		}
		newTermID = parsedID
		cand := buildGhosttySeatCandidateBinding(binding, req.Handle, targetRev, newTermID)
		journal.Phase = JournalCreated
		journal.SeatOp.Phase = SeatOpPhaseMutated
		journal.SeatOp.NewResource = ghosttyTerminalPrefix + newTermID
		journal.SeatOp.CandidateBinding = &cand
		if err := WriteJournal(req.Root, lease, journal); err != nil {
			r.refuse("journal_write_failed", err.Error())
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_ghostty_mutated"); err != nil {
			r.refuse("crash_injected", err.Error())
			return r
		}

		expectedTerms := append(slices.Clone(siblingTerms), newTermID)
		if _, _, cErr := verifyGhosttySeatContext(req.Context, ghosttyBackend, binding); cErr != nil {
			r.Target.Resource = journal.SeatOp.NewResource
			r.refuse("seat_replace_partial", fmt.Sprintf("ghostty context changed after split %s: %v", newTermID, cErr))
			return r
		}
		hasWinNow, liveNow, iErr := inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
		if iErr != nil || !hasWinNow || !sameStringSet(liveNow, expectedTerms) {
			r.Target.Resource = journal.SeatOp.NewResource
			r.refuse("seat_replace_partial", fmt.Sprintf("ghostty window %s inventory changed after split %s", windowID, newTermID))
			return r
		}
		if err := ghosttyBackend.waitHealthy(req.Context, []string{newTermID}); err != nil {
			r.Target.Resource = journal.SeatOp.NewResource
			r.refuse("seat_replace_partial", fmt.Sprintf("ghostty replacement terminal %s did not become ready: %v", newTermID, err))
			return r
		}

		if err := writeReplacementConversation(req, lease, pendingConv); err != nil {
			r.refuse("conversation_write_failed", err.Error())
			return r
		}
		replacementTicket.GhosttySeat = &ghosttyExecution{Layout: binding.LaunchNonce, Terminal: newTermID}
		if err := WriteExecutionTicket(req.Root, lease, replacementTicket); err != nil {
			r.refuse("ticket_write_failed", err.Error())
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_ghostty_ticket_staged"); err != nil {
			r.refuse("crash_injected", err.Error())
			return r
		}

		if _, _, cErr := verifyGhosttySeatContext(req.Context, ghosttyBackend, binding); cErr != nil {
			r.Target.Resource = journal.SeatOp.NewResource
			r.refuse("seat_replace_indeterminate", fmt.Sprintf("ghostty context changed before submitting command to %s: %v", newTermID, cErr))
			return r
		}
		hasWinNow, liveNow, iErr = inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
		if iErr != nil || !hasWinNow || !sameStringSet(liveNow, expectedTerms) {
			r.Target.Resource = journal.SeatOp.NewResource
			r.refuse("seat_replace_indeterminate", fmt.Sprintf("ghostty window %s inventory changed before submitting command to %s", windowID, newTermID))
			return r
		}
		if err := ghosttyBackend.verifyPaneIdle(req.Context, req.Handle, newTermID); err != nil {
			r.Target.Resource = journal.SeatOp.NewResource
			r.refuse("seat_replace_indeterminate", fmt.Sprintf("ghostty replacement terminal %s is not idle before submitting command (%v); inspect terminal %s and rerun amq launch seat replace", newTermID, err, newTermID))
			return r
		}
		if _, err := ghosttyBackend.run(req.Context, "input-text", newTermID, line); err != nil {
			r.Target.Resource = journal.SeatOp.NewResource
			r.refuse("seat_replace_indeterminate", fmt.Sprintf("ghostty failed to send command to terminal %s: %v", newTermID, err))
			return r
		}
		if _, err := ghosttyBackend.run(req.Context, "send-key-enter", newTermID); err != nil {
			r.Target.Resource = journal.SeatOp.NewResource
			r.refuse("seat_replace_indeterminate", fmt.Sprintf("ghostty failed to submit command in terminal %s: %v", newTermID, err))
			return r
		}
	}

	// Release lease so amq __launch-exec inside newTermID can acquire its
	// execution lease, pass verifyGhosttyDispatch, promote capture, and acknowledge.
	leaseReleased = true
	if err := lease.Release(); err != nil {
		r.refuse("lease_release_failed", err.Error())
		return r
	}

	r = finishGhosttySeatReplacement(req, ghosttyBackend, journal, windowID, generation, newTermID, pendingConv, r)
	if r.ExitCode == 0 && !panePresent {
		ghosttyBackend.nameReplacementTerminal(req.Context, req.Session, targetPlanned, newTermID)
	}
	return r
}

func rollbackGhosttyPreDispatch(root *fsq.DeliveryRoot, lease *Lease, journal LaunchJournal) error {
	op := journal.SeatOp
	if err := restoreAttemptSnapshots(root, lease, op.Handle, op.SeatNonce, op.PriorTicket, op.PriorConversation, false); err != nil {
		return err
	}
	return ClearJournal(root, lease, journal)
}

func proveGhosttySeatReplacement(ctx context.Context, req SeatReplaceRequest, ghosttyBackend *GhosttyBackend, op *SeatOpIntent, newTermID string) (exitedAfterAck bool, confirmed bool, fatalReason string, fatalErr error) {
	ticket, tErr := LoadExecutionTicket(req.Root, op.Handle)
	if tErr != nil || ticket.LaunchNonce != op.SeatNonce {
		return false, false, "", nil
	}
	dead := false
	if ticket.GhosttySeat != nil && ticket.GhosttySeat.Holder != nil {
		if state, _ := InspectHolder(*ticket.GhosttySeat.Holder); state == LeaseStale {
			dead = true
		}
	}
	if !dead {
		if cnt, cErr := ghosttyBackend.countLiveTerminals(ctx, []string{newTermID}); cErr == nil && cnt == 0 {
			dead = true
		}
	}
	if !executionProviderReadyForState(ticket, dead) {
		if cnt, cErr := ghosttyBackend.countLiveTerminals(ctx, []string{newTermID}); cErr == nil && cnt == 0 {
			return false, false, "seat_replace_exited_unconfirmed",
				fmt.Errorf("replacement ghostty terminal %s vanished before acknowledgement (ticket=%s); rerun amq launch seat replace --session %s --handle %s to settle absent",
					newTermID, ticket.State, req.Session, op.Handle)
		}
		return false, false, "", nil
	}
	if ticket.GhosttySeat == nil || ticket.GhosttySeat.Layout != op.Baseline.LaunchNonce ||
		ticket.GhosttySeat.Terminal != newTermID || ticket.GhosttySeat.Holder == nil {
		return false, false, "seat_replace_unconfirmed", errors.New("replacement execution ticket ghostty anchor does not match replacement terminal")
	}
	holder := *ticket.GhosttySeat.Holder
	state, _ := InspectHolder(holder)
	if state == LeaseStale {
		return true, true, "", nil
	}
	if state != LeaseValid {
		if cnt, cErr := ghosttyBackend.countLiveTerminals(ctx, []string{newTermID}); cErr == nil && cnt == 0 {
			return true, true, "", nil
		}
		return false, false, "", nil
	}
	terminalTTY, err := ghosttyBackend.run(ctx, "terminal-tty", newTermID)
	if err != nil {
		if cnt, cErr := ghosttyBackend.countLiveTerminals(ctx, []string{newTermID}); cErr == nil && cnt == 0 {
			return true, true, "", nil
		}
		return false, false, "", nil
	}
	tty, err := ghosttyBackend.run(ctx, "process-tty", strconv.Itoa(holder.PID))
	if err != nil || !strings.HasPrefix(tty, "tty") || strings.Contains(tty, "/") || terminalTTY != "/dev/"+tty {
		if st, _ := InspectHolder(holder); st == LeaseStale {
			return true, true, "", nil
		}
		return false, false, "", nil
	}
	image, err := ProcessExecutable(holder.PID)
	if err != nil {
		if st, _ := InspectHolder(holder); st == LeaseStale {
			return true, true, "", nil
		}
		return false, false, "", nil
	}
	path, identity, err := canonicalFile(image)
	if err != nil || path == ticket.AMQExecutable || identity == ticket.AMQExecutableIdentity {
		return false, false, "", nil
	}
	if req.CheckSeatRuntime != nil {
		wake, rtErr := req.CheckSeatRuntime(ticket, SeatReplacement)
		if rtErr != nil || wake == "" {
			if st, _ := InspectHolder(holder); st == LeaseStale {
				return true, true, "", nil
			}
			return false, false, "", nil
		}
	}
	if st, _ := InspectHolder(holder); st == LeaseStale {
		return true, true, "", nil
	} else if st != LeaseValid {
		return false, false, "", nil
	}
	return false, true, "", nil
}

func finishGhosttySeatReplacement(req SeatReplaceRequest, ghosttyBackend *GhosttyBackend, journal LaunchJournal, windowID, generation, newTermID string, pendingConv ConversationRecord, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	r.SeatGeneration = op.SeatNonce
	r.Target.Resource = op.NewResource

	timeout, poll := ghosttyBackend.healthBudget()
	ctx, cancel := context.WithTimeout(req.Context, timeout)
	defer cancel()
	exitedAfterAck := false
	for {
		exited, ok, fatalReason, fatalErr := proveGhosttySeatReplacement(ctx, req, ghosttyBackend, op, newTermID)
		if fatalErr != nil {
			r.refuse(fatalReason, fatalErr.Error())
			return r
		}
		if ok {
			exitedAfterAck = exited
			break
		}
		if ghosttyBackend.doSleep(ctx, poll) != nil || ctx.Err() != nil {
			if ticket, tErr := LoadExecutionTicket(req.Root, op.Handle); tErr == nil && ticket.LaunchNonce == op.SeatNonce && !executionProviderReady(ticket) {
				if idleErr := ghosttyBackend.verifyPaneIdle(req.Context, op.Handle, newTermID); idleErr == nil {
					r.refuse("seat_replace_exited_unconfirmed",
						fmt.Sprintf("replacement in ghostty terminal %s returned to an idle shell before acknowledgement (ticket=%s); inspect terminal %s and run amq launch seat replace --session %s --handle %s --abandon-failed if unprogressed",
							newTermID, ticket.State, newTermID, req.Session, op.Handle))
					return r
				}
			}
			r.refuse("seat_replace_unconfirmed",
				fmt.Sprintf("replacement in ghostty terminal %s did not acknowledge within %s; rerun amq launch seat replace --session %s --handle %s",
					newTermID, timeout, req.Session, op.Handle))
			return r
		}
	}

	return publishGhosttySeatReplacement(req, ghosttyBackend, journal, windowID, generation, newTermID, pendingConv, exitedAfterAck, r)
}

func publishGhosttySeatReplacement(req SeatReplaceRequest, ghosttyBackend *GhosttyBackend, journal LaunchJournal, windowID, generation, newTermID string, pendingConv ConversationRecord, exitedAfterAck bool, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	cand := *op.CandidateBinding

	publish, err := acquireExecutionLease(req.Root, op.SeatNonce)
	if err != nil {
		r.refuse(seatLeaseErrorReason(err), seatLeaseErrorRemedy(err))
		return r
	}
	defer func() {
		if relErr := publish.Release(); relErr != nil && r.ExitCode == 0 {
			r.refuse("lease_release_failed", relErr.Error())
		}
	}()
	if err := publish.LockHandles(boundHandlesSorted(op.Baseline)...); err != nil {
		r.refuse("handle_lock_unavailable", err.Error())
		return r
	}

	liveJournal, hasLiveJournal, jErr := loadOptionalJournal(req.Root)
	if jErr != nil || !hasLiveJournal || !reflect.DeepEqual(liveJournal, journal) {
		r.refuse("launch_journal_unresolved", "seat replacement journal changed before publication; rerun to inspect current state")
		return r
	}
	current, bErr := LoadBinding(req.Root)
	if bErr != nil || (!reflect.DeepEqual(current, op.Baseline) && !reflect.DeepEqual(current, cand)) {
		r.refuse("binding_changed", "layout binding changed before confirmation")
		return r
	}
	if req.Generation != "" && req.Generation != current.EffectiveGeneration() {
		r.refuse("generation_mismatch", "preview the current generation before finishing seat replacement")
		return r
	}
	ticket, tErr := LoadExecutionTicket(req.Root, op.Handle)
	if tErr != nil || ticket.LaunchNonce != op.SeatNonce || !executionProviderReadyForState(ticket, exitedAfterAck) {
		r.refuse("seat_replace_unconfirmed", "replacement execution ticket is not acknowledged")
		return r
	}
	if ticket.GhosttySeat == nil || ticket.GhosttySeat.Layout != op.Baseline.LaunchNonce ||
		ticket.GhosttySeat.Terminal != newTermID || ticket.GhosttySeat.Holder == nil {
		r.refuse("seat_replace_unconfirmed", "replacement execution ticket ghostty anchor does not match replacement terminal")
		return r
	}

	winID, genNow, ctxErr := verifyGhosttySeatContext(req.Context, ghosttyBackend, op.Baseline)
	if ctxErr != nil || winID != windowID || (generation != "" && genNow != generation) {
		r.refuse("layout_changed", fmt.Sprintf("ghostty context changed before publication: %v", ctxErr))
		return r
	}
	candTerms, err := ghosttyBoundTerminalsChecked(cand)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	siblingTerms, err := ghosttySiblingTerminals(op.Baseline, op.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	hasWin, liveTerms, invErr := inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
	if invErr != nil {
		r.refuse("layout_changed", invErr.Error())
		return r
	}
	switch {
	case hasWin && sameStringSet(liveTerms, candTerms):
		if st, _ := InspectHolder(*ticket.GhosttySeat.Holder); st == LeaseStale {
			exitedAfterAck = true
		}
	default:
		liveCount, cntErr := ghosttyBackend.countLiveTerminals(req.Context, []string{newTermID})
		if cntErr != nil {
			r.refuse("layout_changed", cntErr.Error())
			return r
		}
		if liveCount > 0 {
			r.refuse("seat_leaf_moved", fmt.Sprintf("replacement ghostty terminal %s moved outside bound window %s", newTermID, windowID))
			return r
		}
		if (len(siblingTerms) > 0 && hasWin && sameStringSet(liveTerms, siblingTerms)) || (len(siblingTerms) == 0 && !hasWin) {
			exitedAfterAck = true
		} else {
			r.refuse("layout_changed", fmt.Sprintf("bound ghostty window %s changed before publication", windowID))
			return r
		}
	}

	// Finalize conversation preserving wrapper-promoted CaptureReady.
	finalConv, err := keepPromotedCapture(req.Root, pendingConv)
	if err != nil {
		r.refuse("conversation_write_failed", err.Error())
		return r
	}
	if err := writeReplacementConversation(req, publish, finalConv); err != nil {
		r.refuse("conversation_write_failed", err.Error())
		return r
	}

	// Publish CandidateBinding (with NewResource and rotated Revision).
	if !reflect.DeepEqual(current, cand) {
		if err := WriteBinding(req.Root, publish, cand); err != nil {
			r.refuse("binding_write_failed", err.Error())
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_ghostty_binding_published"); err != nil {
			r.refuse("crash_injected", err.Error())
			return r
		}
	}

	if err := ClearJournal(req.Root, publish, liveJournal); err != nil {
		r.refuse("journal_clear_failed", err.Error())
		return r
	}

	r.Generation = op.TargetRevision
	r.Binding = "updated"
	r.Target.Resource = op.NewResource
	r.Target.ConversationDisposition = string(DispositionFresh)
	if req.KeepConversation {
		r.Target.ConversationDisposition = string(DispositionResumed)
	}
	if exitedAfterAck {
		r.refuse("seat_replace_exited_after_ack",
			fmt.Sprintf("replacement for %s acknowledged its new conversation and then exited; binding updated and journal cleared — fix .amq/launch.json if needed and rerun amq launch seat replace", op.Handle))
		return r
	}
	r.Outcome = "replaced"
	r.Reason = "replaced"
	r.ExitCode = 0
	r.ActionRequired = false
	r.Remedy = nil
	return r
}

func resumeGhosttySeatReplace(req SeatReplaceRequest, journal LaunchJournal, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	r.setBackend(op.Baseline.Backend)
	r.setBindingGenerations(op.Baseline)
	r.SeatGeneration = op.SeatNonce
	r.TrustDigest = op.TrustDigest
	r.Target.PreviousResource = op.OldResource
	r.Target.Resource = op.NewResource
	r.SiblingsUntouched = siblingHandlesSorted(op.Baseline, op.Handle)
	if refuseFailedSeatWithoutAbandon(req, op, &r) {
		return r
	}

	curBinding, hasBinding, bErr := loadOptionalBinding(req.Root)
	if bErr != nil {
		r.refuse("binding_unreadable", bErr.Error())
		return r
	}
	if !hasBinding {
		r.Binding = "absent"
		r.Generation = ""
		if req.Generation != "" {
			r.refuse("generation_mismatch", "binding is absent; inspect before retrying")
			return r
		}
		r.refuse("binding_changed", "binding.json disappeared during interrupted seat replacement")
		return r
	}
	r.setBindingGenerations(curBinding)
	if req.Generation != "" && req.Generation != curBinding.EffectiveGeneration() {
		r.refuse("generation_mismatch", "preview the current generation before resuming seat replacement")
		return r
	}
	isBaseline := reflect.DeepEqual(curBinding, op.Baseline)
	isPublished := op.CandidateBinding != nil && reflect.DeepEqual(curBinding, *op.CandidateBinding)
	if !isBaseline && !isPublished {
		r.refuse("binding_changed", "binding.json does not match the recorded seat replacement baseline or candidate")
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

	ghosttyBackend, err := resolveGhosttySeatBackend(req.Backends)
	if err != nil {
		r.refuse("backend_unsupported", err.Error())
		return r
	}
	windowID, generation, ctxErr := verifyGhosttySeatContext(req.Context, ghosttyBackend, op.Baseline)
	if ctxErr != nil {
		r.refuse("backend_unverified", ctxErr.Error())
		return r
	}
	oldTermID, err := parseGhosttyTerminalResource(op.OldResource)
	if err != nil {
		r.refuse("invalid_bound_resource", fmt.Sprintf("invalid old resource %q in ghostty seat journal", op.OldResource))
		return r
	}
	boundTerms, err := ghosttyBoundTerminalsChecked(op.Baseline)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	siblingTerms, err := ghosttySiblingTerminals(op.Baseline, op.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	hasWin, liveTerms, invErr := inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
	if invErr != nil {
		r.refuse("layout_unverified", invErr.Error())
		return r
	}

	// Row 1: Crash after WriteBinding published CandidateBinding and before ClearJournal.
	if isPublished {
		if req.AbandonFailed {
			r.refuse("seat_replace_progressed_evidence", "replacement binding is already published; rerun without --abandon-failed to finalize")
			return r
		}
		newTermID, err := parseGhosttyTerminalResource(op.NewResource)
		if err != nil {
			r.refuse("invalid_bound_resource", fmt.Sprintf("invalid new resource %q in ghostty seat journal", op.NewResource))
			return r
		}
		ticket, hasTicket, tErr := loadOptionalExecutionTicket(req.Root, op.Handle)
		if tErr != nil || !hasTicket || ticket.LaunchNonce != op.SeatNonce ||
			ticket.GhosttySeat == nil || ticket.GhosttySeat.Layout != op.Baseline.LaunchNonce ||
			ticket.GhosttySeat.Terminal != newTermID || ticket.GhosttySeat.Holder == nil {
			r.refuse("seat_replace_unfinished", "published seat replacement ticket is not acknowledged; inspect execution state")
			return r
		}
		candTerms, err := ghosttyBoundTerminalsChecked(*op.CandidateBinding)
		if err != nil {
			r.refuse("invalid_bound_resource", err.Error())
			return r
		}
		exitedAfterAck := false
		switch {
		case hasWin && sameStringSet(liveTerms, candTerms):
			if st, _ := InspectHolder(*ticket.GhosttySeat.Holder); st == LeaseStale {
				exitedAfterAck = true
			}
		default:
			liveCount, cntErr := ghosttyBackend.countLiveTerminals(req.Context, []string{newTermID})
			if cntErr != nil {
				r.refuse("layout_unverified", cntErr.Error())
				return r
			}
			if liveCount > 0 {
				r.refuse("seat_leaf_moved", fmt.Sprintf("published replacement ghostty terminal %s moved outside bound window %s", newTermID, windowID))
				return r
			}
			if (len(siblingTerms) > 0 && hasWin && sameStringSet(liveTerms, siblingTerms)) || (len(siblingTerms) == 0 && !hasWin) {
				exitedAfterAck = true
			} else {
				r.refuse("layout_unverified", fmt.Sprintf("bound ghostty window %s does not match published candidate binding", windowID))
				return r
			}
		}
		if !executionProviderReadyForState(ticket, exitedAfterAck) {
			r.refuse("seat_replace_unfinished", "published replacement ticket has no confirmed execution evidence; inspect execution state")
			return r
		}
		if req.DryRun {
			state, lErr := inspectLeaseLocked(req.Root)
			if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
				r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
				return r
			}
			if exitedAfterAck {
				r.refuse("seat_replace_exited_after_ack", "confirmed replacement exited after binding publication; rerun apply to clear the finalized journal")
				return r
			}
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_finish_published", "would_finish_published", 0, false
			return r
		}
		pendingConv, convErr := replacementConversation(req, "", op.SeatNonce)
		if convErr != nil {
			r.refuse("conversation_unreadable", convErr.Error())
			return r
		}
		return publishGhosttySeatReplacement(req, ghosttyBackend, journal, windowID, generation, newTermID, pendingConv, exitedAfterAck, r)
	}

	// Row 2: Crash after Phase: "intent" (or pre-dispatch in-pane Phase: "mutated").
	preDispatchInPane := op.Phase == SeatOpPhaseMutated && op.NewResource == op.OldResource && !op.Dispatched
	if op.Phase == SeatOpPhaseIntent || preDispatchInPane {
		if req.AbandonFailed && op.Phase == SeatOpPhaseIntent {
			r.refuse("no_failed_replace_to_abandon", "intent journal has no confirmed replacement terminal; rerun without --abandon-failed to inspect or roll back")
			return r
		}
		oldLive, oldErr := ghosttyBackend.countLiveTerminals(req.Context, []string{oldTermID})
		if oldErr != nil {
			r.refuse("layout_unverified", oldErr.Error())
			return r
		}
		// If pre-dispatch in-pane and oldTermID vanished before retry, settle absent cleanly.
		if preDispatchInPane && oldLive == 0 {
			if len(siblingTerms) > 0 && (!hasWin || !sameStringSet(liveTerms, siblingTerms)) {
				r.refuse("layout_unverified", fmt.Sprintf("surviving siblings in ghostty window %s do not match baseline", windowID))
				return r
			}
			if err := verifySettlingAbsentArtifactsAdmissible(req.Root, op, req.AbandonFailed); err != nil {
				r.refuse("seat_rollback_conflict", err.Error())
				return r
			}
			if !verifyRemoveTicketHoldersStale(op.PriorTicket, op.Handle, req.Stop, &r) {
				return r
			}
			stopPlan, stopTargets, ok := preflightTargetVacancyOrStop(req, op.Baseline, op.Handle, settlingTargetResource(op), op.PriorTicket, &r)
			if !ok {
				return r
			}
			disposition := SeatSettlementSettleAbsent
			if req.AbandonFailed {
				disposition = SeatSettlementAbandon
			}
			if req.DryRun {
				state, lErr := inspectLeaseLocked(req.Root)
				if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
					r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
					return r
				}
				if disposition == SeatSettlementAbandon {
					r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_abandon_failed", "would_abandon_failed", 0, false
				} else {
					r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_settle_absent", "would_settle_absent", 0, false
				}
				return r
			}
			return enterGhosttySettlingAbsentFromMutated(req, ghosttyBackend, journal, disposition, stopPlan, stopTargets, r)
		}
		if req.AbandonFailed {
			r.refuse("no_failed_replace_to_abandon", "in-pane seat replace never dispatched keys; rerun without --abandon-failed to roll back cleanly")
			return r
		}
		zeroEffect := !op.Dispatched && ((hasWin && sameStringSet(liveTerms, boundTerms)) ||
			(op.Phase == SeatOpPhaseIntent && hasWin && len(siblingTerms) > 0 && sameStringSet(liveTerms, siblingTerms) && oldLive == 0))
		if !zeroEffect {
			if op.Phase == SeatOpPhaseIntent && op.Dispatched {
				r.refuse("seat_replace_unfinished",
					fmt.Sprintf("ghostty split for %s was dispatched without recording the new terminal id; inspect Ghostty windows (including window %s and any moved split) and run amq cleanup --launch-journal --root %s --dry-run before retrying",
						op.Handle, windowID, shellQuote(req.Root.Base())))
				return r
			}
			r.refuse("seat_replace_unfinished",
				fmt.Sprintf("ghostty seat replace for %s may have mutated window %s (old terminal %s); inspect Ghostty windows and run amq cleanup --launch-journal --root %s --dry-run before retrying",
					op.Handle, windowID, oldTermID, shellQuote(req.Root.Base())))
			return r
		}
		if err := verifyPathBIntentRollbackAdmissible(req.Root, op); err != nil {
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
		return rollbackGhosttyIntentUnderLease(req, ghosttyBackend, journal, windowID, boundTerms, siblingTerms, oldTermID, r)
	}

	// Row 4 / 5 / 6: Phase: "mutated" (NewResource recorded in journal, Dispatched == true, binding still Baseline).
	newTermID, err := parseGhosttyTerminalResource(op.NewResource)
	if err != nil {
		r.refuse("invalid_bound_resource", fmt.Sprintf("invalid new resource %q in ghostty seat journal", op.NewResource))
		return r
	}
	if op.NewResource != op.OldResource {
		oldLive, oldErr := ghosttyBackend.countLiveTerminals(req.Context, []string{oldTermID})
		if oldErr != nil {
			r.refuse("layout_unverified", oldErr.Error())
			return r
		}
		if oldLive > 0 {
			r.refuse("seat_replace_partial",
				fmt.Sprintf("old ghostty terminal %s is still live alongside replacement terminal %s; close both terminals and rerun amq launch seat replace --session %s --handle %s",
					oldTermID, newTermID, req.Session, op.Handle))
			return r
		}
	}

	candTerms, err := ghosttyBoundTerminalsChecked(*op.CandidateBinding)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}

	curTicket, hasTicket, tErr := loadOptionalExecutionTicket(req.Root, op.Handle)
	if tErr != nil {
		r.refuse("ticket_unverified", tErr.Error())
		return r
	}
	ticketForSeatNonce := hasTicket && curTicket.LaunchNonce == op.SeatNonce

	newLive, newErr := ghosttyBackend.countLiveTerminals(req.Context, []string{newTermID})
	if newErr != nil {
		r.refuse("layout_unverified", newErr.Error())
		return r
	}

	// Case A: Replacement terminal (and old terminal) are globally absent.
	if newLive == 0 {
		if len(siblingTerms) > 0 && (!hasWin || !sameStringSet(liveTerms, siblingTerms)) {
			r.refuse("layout_unverified", fmt.Sprintf("surviving siblings in ghostty window %s do not match baseline", windowID))
			return r
		}
		if err := verifySettlingAbsentArtifactsAdmissible(req.Root, op, req.AbandonFailed); err != nil {
			if req.AbandonFailed {
				r.refuse("seat_replace_progressed_evidence", fmt.Sprintf("cannot abandon progressed seat replace for %s: %v", op.Handle, err))
			} else {
				r.refuse("seat_replace_unfinished", fmt.Sprintf("ghostty replacement terminal %s is absent while artifacts progressed (%v); inspect before reconciling", newTermID, err))
			}
			return r
		}
		if !verifyRemoveTicketHoldersStale(op.PriorTicket, op.Handle, req.Stop, &r) {
			return r
		}
		if ticketForSeatNonce && !verifyRemoveTicketHoldersStale(&curTicket, op.Handle, req.Stop, &r) {
			return r
		}
		stopPlan, stopTargets, ok := preflightTargetVacancyOrStop(req, op.Baseline, op.Handle, settlingTargetResource(op), op.PriorTicket, &r)
		if !ok {
			return r
		}
		if req.Stop && len(stopTargets) > 0 && stopTargets[0].StopState != "" {
			r.Target.StopState = stopTargets[0].StopState
		}
		disposition := SeatSettlementSettleAbsent
		if req.AbandonFailed {
			disposition = SeatSettlementAbandon
		}
		if req.DryRun {
			state, lErr := inspectLeaseLocked(req.Root)
			if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
				r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
				return r
			}
			if disposition == SeatSettlementAbandon {
				r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_abandon_failed", "would_abandon_failed", 0, false
			} else {
				r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_settle_absent", "would_settle_absent", 0, false
			}
			return r
		}
		return enterGhosttySettlingAbsentFromMutated(req, ghosttyBackend, journal, disposition, stopPlan, stopTargets, r)
	}

	// Replacement terminal is still present somewhere in Ghostty.
	if !hasWin || !sameStringSet(liveTerms, candTerms) {
		r.refuse("seat_leaf_moved", fmt.Sprintf("replacement ghostty terminal %s moved outside bound window %s or sibling inventory drifted", newTermID, windowID))
		return r
	}

	// Crash after Phase: "mutated" BEFORE SeatNonce ticket was written (absent-pane split path):
	// never write a late ticket after OS lease release!
	if !ticketForSeatNonce {
		if req.AbandonFailed {
			if !verifyGhosttyTargetPaneVacant(req.Context, ghosttyBackend, newTermID, op.Handle, op.PriorTicket, req.Stop, &r) {
				return r
			}
			if err := verifySettlingAbsentArtifactsAdmissible(req.Root, op, req.AbandonFailed); err != nil {
				r.refuse("seat_replace_progressed_evidence", err.Error())
				return r
			}
			if !verifyRemoveTicketHoldersStale(op.PriorTicket, op.Handle, req.Stop, &r) {
				return r
			}
			stopPlan, stopTargets, ok := preflightTargetVacancyOrStop(req, op.Baseline, op.Handle, op.NewResource, op.PriorTicket, &r)
			if !ok {
				return r
			}
			if req.DryRun {
				state, lErr := inspectLeaseLocked(req.Root)
				if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
					r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
					return r
				}
				r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_abandon_failed", "would_abandon_failed", 0, false
				return r
			}
			return enterGhosttySettlingAbsentFromMutated(req, ghosttyBackend, journal, SeatSettlementAbandon, stopPlan, stopTargets, r)
		}
		r.refuse("seat_replace_partial",
			fmt.Sprintf("ghostty created replacement terminal %s before the replacement ticket was written; close terminal %s or run amq launch seat replace --session %s --handle %s --abandon-failed if idle",
				newTermID, newTermID, req.Session, op.Handle))
		return r
	}

	// Ticket for SeatNonce IS on disk and newTermID is in the bound window.
	exitedAfterAck := false
	if curTicket.GhosttySeat != nil && curTicket.GhosttySeat.Holder != nil {
		if st, _ := InspectHolder(*curTicket.GhosttySeat.Holder); st == LeaseStale {
			exitedAfterAck = true
		}
	}
	if executionProviderReadyForState(curTicket, exitedAfterAck) {
		if req.AbandonFailed {
			r.refuse("seat_replace_progressed_evidence", "replacement already acknowledged its new conversation; rerun without --abandon-failed to finalize")
			return r
		}
		if req.DryRun {
			state, lErr := inspectLeaseLocked(req.Root)
			if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
				r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
				return r
			}
			if exitedAfterAck {
				r.refuse("seat_replace_exited_after_ack", "replacement acknowledged its new conversation and then exited; rerun apply to publish updated binding and clear journal")
				return r
			}
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_resume_verification", "would_resume_verification", 0, false
			return r
		}
		pendingConv, convErr := replacementConversation(req, "", op.SeatNonce)
		if convErr != nil {
			r.refuse("conversation_unreadable", convErr.Error())
			return r
		}
		if exitedAfterAck {
			return publishGhosttySeatReplacement(req, ghosttyBackend, journal, windowID, generation, newTermID, pendingConv, true, r)
		}
		return finishGhosttySeatReplacement(req, ghosttyBackend, journal, windowID, generation, newTermID, pendingConv, r)
	}

	// Ticket is NOT yet acknowledged: check whether terminal is idle (unprogressed) or busy (still running).
	paneIdleErr := ghosttyBackend.verifyPaneIdle(req.Context, op.Handle, newTermID)
	if paneIdleErr != nil {
		// Terminal is busy (command or wrapper running).
		if req.AbandonFailed {
			r.refuse("seat_live_or_unverified", fmt.Sprintf("replacement ghostty terminal %s is not idle (%v); exit it before running --abandon-failed", newTermID, paneIdleErr))
			return r
		}
		if req.DryRun {
			state, lErr := inspectLeaseLocked(req.Root)
			if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
				r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
				return r
			}
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_resume_verification", "would_resume_verification", 0, false
			return r
		}
		pendingConv, convErr := replacementConversation(req, "", op.SeatNonce)
		if convErr != nil {
			r.refuse("conversation_unreadable", convErr.Error())
			return r
		}
		return finishGhosttySeatReplacement(req, ghosttyBackend, journal, windowID, generation, newTermID, pendingConv, r)
	}

	// Terminal is sitting at an idle shell before acknowledgement.
	if !req.AbandonFailed {
		r.refuse("seat_replace_exited_unconfirmed",
			fmt.Sprintf("replacement ghostty terminal %s is idle before acknowledgement (ticket=%s); inspect terminal %s and run amq launch seat replace --session %s --handle %s --abandon-failed if unprogressed",
				newTermID, curTicket.State, newTermID, req.Session, op.Handle))
		return r
	}
	if err := verifySettlingAbsentArtifactsAdmissible(req.Root, op, req.AbandonFailed); err != nil {
		r.refuse("seat_replace_progressed_evidence", fmt.Sprintf("cannot abandon progressed replacement for %s: %v", op.Handle, err))
		return r
	}
	if !verifyRemoveTicketHoldersStale(op.PriorTicket, op.Handle, req.Stop, &r) {
		return r
	}
	if !verifyRemoveTicketHoldersStale(&curTicket, op.Handle, req.Stop, &r) {
		return r
	}
	stopPlan, stopTargets, ok := preflightTargetVacancyOrStop(req, op.Baseline, op.Handle, op.NewResource, op.PriorTicket, &r)
	if !ok {
		return r
	}
	if req.DryRun {
		state, lErr := inspectLeaseLocked(req.Root)
		if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
			r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
			return r
		}
		r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_abandon_failed", "would_abandon_failed", 0, false
		return r
	}
	return enterGhosttySettlingAbsentFromMutated(req, ghosttyBackend, journal, SeatSettlementAbandon, stopPlan, stopTargets, r)
}

func rollbackGhosttyIntentUnderLease(req SeatReplaceRequest, ghosttyBackend *GhosttyBackend, journal LaunchJournal, windowID string, boundTerms, siblingTerms []string, oldTermID string, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	lease, err := acquireLeaseWithPreflight(req.Root, op.SeatNonce, req.Preflight, req.admission())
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
		r.refuse("launch_journal_unresolved", "seat replacement journal changed before lock acquisition")
		return r
	}
	liveBinding, bErr := LoadBinding(req.Root)
	if bErr != nil || !reflect.DeepEqual(liveBinding, op.Baseline) {
		r.refuse("binding_changed", "binding changed before clean rollback")
		return r
	}
	if _, _, ctxErr := verifyGhosttySeatContext(req.Context, ghosttyBackend, op.Baseline); ctxErr != nil {
		r.refuse("layout_changed", ctxErr.Error())
		return r
	}
	hasWin, liveTerms, invErr := inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
	if invErr != nil {
		r.refuse("layout_changed", invErr.Error())
		return r
	}
	oldLive, oldErr := ghosttyBackend.countLiveTerminals(req.Context, []string{oldTermID})
	if oldErr != nil {
		r.refuse("layout_changed", oldErr.Error())
		return r
	}
	zeroEffect := !op.Dispatched && ((hasWin && sameStringSet(liveTerms, boundTerms)) ||
		(op.Phase == SeatOpPhaseIntent && hasWin && len(siblingTerms) > 0 && sameStringSet(liveTerms, siblingTerms) && oldLive == 0))
	if !zeroEffect {
		r.refuse("seat_replace_unfinished",
			fmt.Sprintf("ghostty window state cannot prove zero effect before rollback; inspect Ghostty windows and run amq cleanup --launch-journal --root %s --dry-run before retrying",
				shellQuote(req.Root.Base())))
		return r
	}
	if err := restoreAttemptSnapshots(req.Root, lease, op.Handle, op.SeatNonce, op.PriorTicket, op.PriorConversation, false); err != nil {
		r.refuse("seat_rollback_conflict", err.Error())
		return r
	}
	if err := ClearJournal(req.Root, lease, liveJournal); err != nil {
		r.refuse("journal_clear_failed", err.Error())
		return r
	}
	r.refuse("seat_op_aborted_clean", "previous ghostty seat replace attempt made no backend mutation and snapshots were restored cleanly; rerun amq launch seat replace")
	return r
}

func enterGhosttySettlingAbsentFromMutated(req SeatReplaceRequest, ghosttyBackend *GhosttyBackend, journal LaunchJournal, disposition string, stopPlan StopSeatPlan, stopTargets []LayoutCloseTarget, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	lease, err := acquireLeaseWithPreflight(req.Root, op.SeatNonce, req.Preflight, req.admission())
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
		r.refuse("launch_journal_unresolved", "seat replacement journal changed before settlement")
		return r
	}
	liveBinding, bErr := LoadBinding(req.Root)
	if bErr != nil || !reflect.DeepEqual(liveBinding, op.Baseline) {
		r.refuse("binding_changed", "binding changed before settlement")
		return r
	}
	if err := verifySettlingAbsentArtifactsAdmissible(req.Root, op, req.AbandonFailed); err != nil {
		r.refuse("seat_rollback_conflict", err.Error())
		return r
	}
	if !verifyRemoveTicketHoldersStale(op.PriorTicket, op.Handle, req.Stop, &r) {
		return r
	}
	if curTicket, hasT, tErr := loadOptionalExecutionTicket(req.Root, op.Handle); tErr != nil {
		r.refuse("ticket_unverified", tErr.Error())
		return r
	} else if hasT && !verifyRemoveTicketHoldersStale(&curTicket, op.Handle, req.Stop, &r) {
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
			curJ, hasJ, cErr := loadOptionalJournal(req.Root)
			if cErr != nil || !hasJ || !reflect.DeepEqual(curJ, liveJournal) {
				return errors.New("seat replacement journal changed during wake retirement")
			}
			curB, cbErr := LoadBinding(req.Root)
			if cbErr != nil || !reflect.DeepEqual(curB, op.Baseline) {
				return errors.New("launch binding changed during wake retirement")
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
		if _, _, ok := preflightTargetVacancyOrStop(req, op.Baseline, op.Handle, settlingTargetResource(op), op.PriorTicket, &r); !ok {
			return r
		}
	}

	settlement := buildSeatOpSettlement(op.Baseline, op.Handle, op.TargetRevision, disposition)
	settling := liveJournal
	settlingOp := *liveJournal.SeatOp
	settlingOp.Phase = SeatOpPhaseSettlingAbsent
	settlingOp.CandidateBinding = nil
	settlingOp.Settlement = settlement
	settling.SeatOp = &settlingOp
	if err := WriteJournal(req.Root, lease, settling); err != nil {
		r.refuse("journal_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_ghostty_settling_written"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}
	return applyGhosttySettlingAbsentSteps(req, ghosttyBackend, lease, settling, r)
}

func resumeGhosttySettlingAbsentSeatOp(req SeatReplaceRequest, journal LaunchJournal, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	settlement := op.Settlement
	targetRes := settlingTargetResource(op)
	r.setBackend(op.Baseline.Backend)
	r.setBindingGenerations(op.Baseline)
	r.SeatGeneration = op.SeatNonce
	r.Target.PreviousResource = op.OldResource
	r.Target.Resource = targetRes
	r.SiblingsUntouched = siblingHandlesSorted(op.Baseline, op.Handle)

	curBinding, hasBinding, bErr := loadOptionalBinding(req.Root)
	if bErr != nil {
		r.refuse("binding_unreadable", bErr.Error())
		return r
	}
	if !validateSettlingAbsentBinding(req.Generation, op, curBinding, hasBinding, &r) {
		return r
	}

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

	ghosttyBackend, err := resolveGhosttySeatBackend(req.Backends)
	if err != nil {
		r.refuse("backend_unsupported", err.Error())
		return r
	}
	windowID, _, ctxErr := verifyGhosttySeatContext(req.Context, ghosttyBackend, op.Baseline)
	if ctxErr != nil {
		r.refuse("backend_unverified", ctxErr.Error())
		return r
	}
	targetTermID, err := parseGhosttyTerminalResource(targetRes)
	if err != nil {
		r.refuse("invalid_bound_resource", fmt.Sprintf("invalid ghostty resource %q in settlement journal", targetRes))
		return r
	}
	siblingTerms, err := ghosttySiblingTerminals(op.Baseline, op.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	if refuseFailedSeatWithoutAbandon(req, op, &r) {
		return r
	}
	if err := verifySettlingAbsentArtifactsAdmissible(req.Root, op, req.AbandonFailed || op.abandonConsented()); err != nil {
		r.refuse("seat_rollback_conflict", err.Error())
		return r
	}

	hasWin, liveTerms, invErr := inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
	if invErr != nil {
		r.refuse("layout_unverified", invErr.Error())
		return r
	}
	liveCount, cntErr := ghosttyBackend.countLiveTerminals(req.Context, []string{targetTermID})
	if cntErr != nil {
		r.refuse("layout_unverified", cntErr.Error())
		return r
	}
	expectedWithTarget := append(slices.Clone(siblingTerms), targetTermID)
	if liveCount > 0 {
		if !hasWin || !sameStringSet(liveTerms, expectedWithTarget) {
			r.refuse("seat_leaf_moved", fmt.Sprintf("ghostty terminal %s is outside bound window %s or sibling inventory drifted", targetTermID, windowID))
			return r
		}
		if !verifyGhosttyTargetPaneVacant(req.Context, ghosttyBackend, targetTermID, op.Handle, op.PriorTicket, req.Stop, &r) {
			return r
		}
	} else if !settlement.BindingAbsent {
		if !hasWin || !sameStringSet(liveTerms, siblingTerms) {
			r.refuse("layout_unverified", fmt.Sprintf("surviving siblings in ghostty window %s do not match baseline", windowID))
			return r
		}
	}
	if !verifyRemoveTicketHoldersStale(op.PriorTicket, op.Handle, req.Stop, &r) {
		return r
	}
	if curTicket, hasT, tErr := loadOptionalExecutionTicket(req.Root, op.Handle); tErr != nil {
		r.refuse("ticket_unverified", tErr.Error())
		return r
	} else if hasT && !verifyRemoveTicketHoldersStale(&curTicket, op.Handle, req.Stop, &r) {
		return r
	}
	stopPlan, stopTargets, ok := preflightTargetVacancyOrStop(req, op.Baseline, op.Handle, targetRes, op.PriorTicket, &r)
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
		if req.AbandonFailed || settlement.Disposition == SeatSettlementAbandon {
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_abandon_failed", "would_abandon_failed", 0, false
		} else {
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_settle_absent", "would_settle_absent", 0, false
		}
		return r
	}

	lease, err := acquireLeaseWithPreflight(req.Root, op.SeatNonce, req.Preflight, req.admission())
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
		r.refuse("launch_journal_unresolved", "launch settlement journal changed before lock acquisition")
		return r
	}
	liveBinding, hasLiveBinding, bErr := loadOptionalBinding(req.Root)
	if bErr != nil {
		r.refuse("binding_unreadable", bErr.Error())
		return r
	}
	if !validateSettlingAbsentBinding(req.Generation, liveJournal.SeatOp, liveBinding, hasLiveBinding, &r) {
		return r
	}
	liveJournal, err = recordSettlingAbsentAbandonConsent(req, lease, liveJournal)
	if err != nil {
		r.refuse("journal_write_failed", err.Error())
		return r
	}
	if err := verifySettlingAbsentArtifactsAdmissible(req.Root, liveJournal.SeatOp, liveJournal.SeatOp.abandonConsented()); err != nil {
		r.refuse("seat_rollback_conflict", err.Error())
		return r
	}
	if !verifyRemoveTicketHoldersStale(liveJournal.SeatOp.PriorTicket, liveJournal.SeatOp.Handle, req.Stop, &r) {
		return r
	}
	if curTicket, hasT, tErr := loadOptionalExecutionTicket(req.Root, liveJournal.SeatOp.Handle); tErr != nil {
		r.refuse("ticket_unverified", tErr.Error())
		return r
	} else if hasT && !verifyRemoveTicketHoldersStale(&curTicket, liveJournal.SeatOp.Handle, req.Stop, &r) {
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
			curJ, hasJ, cErr := loadOptionalJournal(req.Root)
			if cErr != nil || !hasJ || !reflect.DeepEqual(curJ, liveJournal) {
				return errors.New("launch settlement journal changed during wake retirement")
			}
			curB, hasB, cbErr := loadOptionalBinding(req.Root)
			if cbErr != nil || hasB != hasLiveBinding || (hasB && !reflect.DeepEqual(curB, liveBinding)) {
				return errors.New("launch binding changed during wake retirement")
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
		if _, _, ok := preflightTargetVacancyOrStop(req, liveJournal.SeatOp.Baseline, liveJournal.SeatOp.Handle, targetRes, liveJournal.SeatOp.PriorTicket, &r); !ok {
			return r
		}
	}
	return applyGhosttySettlingAbsentSteps(req, ghosttyBackend, lease, liveJournal, r)
}

func applyGhosttySettlingAbsentSteps(req SeatReplaceRequest, ghosttyBackend *GhosttyBackend, lease *Lease, journal LaunchJournal, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	settlement := op.Settlement
	targetRes := settlingTargetResource(op)
	targetTermID, _ := parseGhosttyTerminalResource(targetRes)

	windowID, generation, ctxErr := verifyGhosttySeatContext(req.Context, ghosttyBackend, op.Baseline)
	if ctxErr != nil {
		r.refuse("layout_changed", ctxErr.Error())
		return r
	}
	siblingTerms, err := ghosttySiblingTerminals(op.Baseline, op.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	expectedWithTarget := append(slices.Clone(siblingTerms), targetTermID)
	liveCount, cntErr := ghosttyBackend.countLiveTerminals(req.Context, []string{targetTermID})
	if cntErr != nil {
		r.refuse("layout_changed", cntErr.Error())
		return r
	}
	if liveCount > 0 {
		hasWin, liveTerms, invErr := inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
		if invErr != nil || !hasWin || !sameStringSet(liveTerms, expectedWithTarget) {
			r.refuse("seat_leaf_moved", fmt.Sprintf("ghostty terminal %s is outside bound window %s", targetTermID, windowID))
			return r
		}
		if closeErr := closeGhosttyVacantTerminal(req.Context, ghosttyBackend, windowID, generation, targetTermID, op.Handle); closeErr != nil {
			if _, busy := errors.AsType[*ghosttyPaneBusyError](closeErr); busy {
				r.refuse("seat_live_or_unverified", closeErr.Error())
				return r
			}
			r.refuse("seat_close_failed", closeErr.Error())
			return r
		}
	}

	// Confirm global absence of targetTermID (and OldResource if distinct),
	// app-generation, and exact surviving sibling set before durable writes.
	if _, _, ctxErr2 := verifyGhosttySeatContext(req.Context, ghosttyBackend, op.Baseline); ctxErr2 != nil {
		r.refuse("seat_close_unconfirmed", ctxErr2.Error())
		return r
	}
	if liveAfter, errAfter := ghosttyBackend.countLiveTerminals(req.Context, []string{targetTermID}); errAfter != nil || liveAfter > 0 {
		r.refuse("seat_close_unconfirmed", fmt.Sprintf("ghostty terminal %s is not confirmed globally absent", targetTermID))
		return r
	}
	if op.NewResource != "" && op.OldResource != "" && op.OldResource != op.NewResource {
		if oldTermID, pErr := parseGhosttyTerminalResource(op.OldResource); pErr == nil {
			if oldLive, oErr := ghosttyBackend.countLiveTerminals(req.Context, []string{oldTermID}); oErr != nil || oldLive > 0 {
				r.refuse("seat_close_unconfirmed", fmt.Sprintf("old ghostty terminal %s is not confirmed globally absent", oldTermID))
				return r
			}
		}
	}
	if !settlement.BindingAbsent {
		hasWin2, liveTerms2, invErr2 := inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
		if invErr2 != nil || !hasWin2 || !sameStringSet(liveTerms2, siblingTerms) {
			r.refuse("layout_changed", fmt.Sprintf("surviving siblings in ghostty window %s changed before settlement commit", windowID))
			return r
		}
	}
	if err := callCrashHook(req.CrashHook, "seat_settling_pane_closed"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Step 3: Idempotently restore PriorConversation.
	if err := restoreConversationSnapshot(req.Root, lease, op.Handle, op.SeatNonce, op.PriorConversation); err != nil {
		r.refuse("seat_rollback_conflict", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_settling_conv_restored"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Step 4: Idempotently unlink staged SeatNonce ticket OR retire untouched PriorTicket.
	curTicket, hasTicket, tErr := loadOptionalExecutionTicket(req.Root, op.Handle)
	if tErr != nil {
		r.refuse("ticket_unverified", tErr.Error())
		return r
	}
	if hasTicket {
		if stagedSeatTicketPending(curTicket, op.SeatNonce) || op.abandonConsented() && FailedSeatTicketAbandonable(curTicket, op.SeatNonce) {
			if err := unlinkAbandonableSeatTicket(req.Root, lease, op.Handle, op.SeatNonce, op.abandonConsented()); err != nil {
				r.refuse("seat_rollback_conflict", err.Error())
				return r
			}
		} else if op.PriorTicket != nil && reflect.DeepEqual(curTicket, *op.PriorTicket) {
			if _, err := RetireRemovedSeatTicket(req.Root, lease, op.Handle, op.PriorTicket); err != nil {
				r.refuse("seat_rollback_conflict", err.Error())
				return r
			}
		} else {
			r.refuse("seat_rollback_conflict", fmt.Sprintf("execution ticket for %s is neither staged pending nor exact prior snapshot", op.Handle))
			return r
		}
	}

	// Step 5: Idempotently publish SettledBinding or unlink binding.json (sole seat).
	curBinding, hasBinding, bErr := loadOptionalBinding(req.Root)
	if bErr != nil {
		r.refuse("binding_unreadable", bErr.Error())
		return r
	}
	if settlement.BindingAbsent {
		if hasBinding {
			if !reflect.DeepEqual(curBinding, op.Baseline) {
				r.refuse("binding_changed", "binding changed before sole-seat unlink")
				return r
			}
			if err := unlinkBindingUnderLease(req.Root, lease); err != nil {
				r.refuse("binding_remove_failed", err.Error())
				return r
			}
		}
		r.Binding = "absent"
		r.Generation = ""
	} else {
		if !hasBinding {
			r.refuse("binding_changed", "binding disappeared before sibling settlement")
			return r
		}
		if !reflect.DeepEqual(curBinding, *settlement.SettledBinding) {
			if !reflect.DeepEqual(curBinding, op.Baseline) {
				r.refuse("binding_changed", "binding changed before sibling settlement")
				return r
			}
			if err := WriteBinding(req.Root, lease, *settlement.SettledBinding); err != nil {
				r.refuse("binding_write_failed", err.Error())
				return r
			}
		}
		r.Binding = "updated"
		r.Generation = op.TargetRevision
	}
	if err := callCrashHook(req.CrashHook, "seat_settling_binding_done"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Step 6: Clear journal and report disposition outcome.
	if err := ClearJournal(req.Root, lease, journal); err != nil {
		r.refuse("journal_clear_failed", err.Error())
		return r
	}
	if settlement.Disposition == SeatSettlementAbandon {
		r.Outcome = "abandoned_failed"
		r.Reason = "abandoned_failed"
		r.ExitCode = 0
		r.ActionRequired = false
		r.Remedy = nil
		return r
	}
	r.refuse("seat_replace_settled_absent",
		fmt.Sprintf("absent ghostty seat %s was settled cleanly and binding was updated; run amq launch to recreate or remove it from .amq/launch.json", op.Handle))
	return r
}

// removeGhosttySeat executes declaration-first `amq launch seat remove` on Ghostty.
func removeGhosttySeat(req SeatRemoveRequest, binding BindingRecord, r SeatReplaceResult) SeatReplaceResult {
	ghosttyBackend, err := resolveGhosttySeatBackend(req.Backends)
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

	// Declaration-first guard: fail closed while --handle is still declared.
	if reason, dErr := verifyHandleUndeclared(req.LoadConfig, req.Handle); dErr != nil {
		r.refuse(reason, dErr.Error())
		return r
	}

	// Load and validate prior execution ticket (when present).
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

	oldTermID, err := parseGhosttyTerminalResource(targetRes.OpaqueID)
	if err != nil {
		r.refuse("invalid_bound_resource", fmt.Sprintf("bound resource %q for %s is not a ghostty terminal", targetRes.OpaqueID, req.Handle))
		return r
	}
	windowID, _, ctxErr := verifyGhosttySeatContext(req.Context, ghosttyBackend, binding)
	if ctxErr != nil {
		r.refuse("layout_unverified", ctxErr.Error())
		return r
	}
	boundTerms, err := ghosttyBoundTerminalsChecked(binding)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	siblingTerms, err := ghosttySiblingTerminals(binding, req.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	hasWin, liveTerms, invErr := inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
	if invErr != nil {
		r.refuse("layout_unverified", invErr.Error())
		return r
	}

	panePresent := false
	switch {
	case hasWin && sameStringSet(liveTerms, boundTerms):
		panePresent = true
		if !verifyGhosttyTargetPaneVacant(req.Context, ghosttyBackend, oldTermID, req.Handle, priorTicketPtr, req.Stop, &r) {
			return r
		}
	default:
		liveCount, cntErr := ghosttyBackend.countLiveTerminals(req.Context, []string{oldTermID})
		if cntErr != nil {
			r.refuse("layout_unverified", cntErr.Error())
			return r
		}
		switch {
		case liveCount > 0:
			r.refuse("seat_leaf_moved", fmt.Sprintf("ghostty terminal %s for %s moved outside bound window %s", oldTermID, req.Handle, windowID))
			return r
		case hasWin && sameStringSet(liveTerms, siblingTerms):
			panePresent = false
		default:
			r.refuse("layout_unverified", fmt.Sprintf("bound ghostty window %s terminal inventory differs from binding", windowID))
			return r
		}
	}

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

	// Revalidate under held lease before any mutation.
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
	if err := verifyTicketMatchesPreflight(req.Root, req.Handle, priorTicketPtr); err != nil {
		r.refuse("ticket_changed", err.Error())
		return r
	}
	var generation string
	windowID, generation, ctxErr = verifyGhosttySeatContext(req.Context, ghosttyBackend, binding)
	if ctxErr != nil {
		r.refuse("layout_changed", ctxErr.Error())
		return r
	}
	hasWin, liveTerms, invErr = inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
	if invErr != nil {
		r.refuse("layout_changed", invErr.Error())
		return r
	}
	if panePresent {
		if !hasWin || !sameStringSet(liveTerms, boundTerms) {
			r.refuse("layout_changed", fmt.Sprintf("bound ghostty window %s changed before seat removal", windowID))
			return r
		}
		if !verifyGhosttyTargetPaneVacant(req.Context, ghosttyBackend, oldTermID, req.Handle, priorTicketPtr, req.Stop, &r) {
			return r
		}
	} else {
		liveCount, cntErr := ghosttyBackend.countLiveTerminals(req.Context, []string{oldTermID})
		if cntErr != nil || liveCount > 0 || !hasWin || !sameStringSet(liveTerms, siblingTerms) {
			r.refuse("layout_changed", fmt.Sprintf("bound ghostty window %s changed before seat removal", windowID))
			return r
		}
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
			if cErr != nil || !reflect.DeepEqual(cur, binding) {
				return errors.New("launch binding changed during wake retirement")
			}
			if _, jp, je := loadOptionalJournal(req.Root); je != nil || jp {
				return errors.New("launch journal appeared during wake retirement")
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
		if _, _, ok := preflightRemoveVacancyOrStop(req, binding, targetRes.OpaqueID, priorTicketPtr, &r); !ok {
			return r
		}
	}

	cand := buildSeatRemoveCandidateBinding(binding, req.Handle, targetRev)
	journal, err := newSeatRemoveJournal(req, binding, priorTicketPtr, targetRev, targetRes.OpaqueID)
	if err != nil {
		r.refuse("journal_build_failed", err.Error())
		return r
	}

	if panePresent {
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
		if closeErr := closeGhosttyVacantTerminal(req.Context, ghosttyBackend, windowID, generation, oldTermID, req.Handle); closeErr != nil {
			if _, busy := errors.AsType[*ghosttyPaneBusyError](closeErr); busy {
				if clearErr := ClearJournal(req.Root, lease, journal); clearErr != nil {
					r.refuse("journal_clear_failed", clearErr.Error())
					return r
				}
				r.refuse("seat_state_changed", closeErr.Error())
				return r
			}
			r.refuse("seat_remove_unfinished", fmt.Sprintf("ghostty did not confirm closing terminal %s: %v; rerun amq launch seat remove --session %s --handle %s --dry-run", oldTermID, closeErr, req.Session, req.Handle))
			return r
		}
		if _, _, ctxErr2 := verifyGhosttySeatContext(req.Context, ghosttyBackend, binding); ctxErr2 != nil {
			r.refuse("seat_remove_unfinished", fmt.Sprintf("could not verify ghostty context after closing terminal %s: %v", oldTermID, ctxErr2))
			return r
		}
		if liveAfter, errAfter := ghosttyBackend.countLiveTerminals(req.Context, []string{oldTermID}); errAfter != nil || liveAfter > 0 {
			if errAfter == nil && liveAfter > 0 {
				r.refuse("seat_leaf_moved", fmt.Sprintf("ghostty terminal %s still exists after close", oldTermID))
				return r
			}
			r.refuse("seat_remove_unfinished", fmt.Sprintf("could not confirm absence of ghostty terminal %s: %v", oldTermID, errAfter))
			return r
		}
		hasWin2, liveTerms2, invErr2 := inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
		if invErr2 != nil || !hasWin2 || !sameStringSet(liveTerms2, siblingTerms) {
			r.refuse("seat_remove_unfinished", fmt.Sprintf("ghostty window %s surviving sibling inventory could not be confirmed after close", windowID))
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_remove_pane_closed"); err != nil {
			r.refuse("crash_injected", err.Error())
			return r
		}
	}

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

	// Revalidate declaration-first and target vacancy right before publishing
	// (including when --stop retired an earlier wake before pane close) so any
	// newly arrived wake or redeclaration preserves the mutated journal for retry.
	if reason, dErr := verifyHandleUndeclared(req.LoadConfig, req.Handle); dErr != nil {
		r.refuse(reason, dErr.Error())
		return r
	}
	if !verifyRemoveTicketHoldersStale(priorTicketPtr, req.Handle, req.Stop, &r) {
		return r
	}
	if !verifyRemovePostCloseVacant(req, binding, targetRes.OpaqueID, priorTicketPtr, &r) {
		return r
	}

	return commitRemoveSeatUnderLease(req, lease, journal, cand, priorTicketPtr, r)
}

func recoverRemoveGhosttySeatOp(req SeatRemoveRequest, journal LaunchJournal, curBinding, cand BindingRecord, isPublished bool, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	ghosttyBackend, err := resolveGhosttySeatBackend(req.Backends)
	if err != nil {
		r.refuse("backend_unverified", err.Error())
		return r
	}
	oldTermID, err := parseGhosttyTerminalResource(op.OldResource)
	if err != nil {
		r.refuse("invalid_bound_resource", fmt.Sprintf("invalid old resource %q in ghostty seat remove journal", op.OldResource))
		return r
	}
	windowID, _, ctxErr := verifyGhosttySeatContext(req.Context, ghosttyBackend, op.Baseline)
	if ctxErr != nil {
		r.refuse("layout_unverified", ctxErr.Error())
		return r
	}
	boundTerms, err := ghosttyBoundTerminalsChecked(op.Baseline)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	siblingTerms, err := ghosttySiblingTerminals(op.Baseline, op.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	hasWin, liveTerms, invErr := inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
	if invErr != nil {
		r.refuse("layout_unverified", invErr.Error())
		return r
	}
	oldLive, cntErr := ghosttyBackend.countLiveTerminals(req.Context, []string{oldTermID})
	if cntErr != nil {
		r.refuse("layout_unverified", cntErr.Error())
		return r
	}

	// Row 1: Crash after WriteBinding published CandidateBinding and before ClearJournal.
	if isPublished {
		if oldLive > 0 {
			r.refuse("seat_leaf_moved", fmt.Sprintf("removed ghostty terminal %s still exists", oldTermID))
			return r
		}
		if !hasWin || !sameStringSet(liveTerms, siblingTerms) {
			r.refuse("layout_unverified", fmt.Sprintf("surviving siblings in ghostty window %s do not match published binding", windowID))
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
		return finalizeRemoveGhosttySeatUnderLease(req, ghosttyBackend, journal, *op.CandidateBinding, windowID, siblingTerms, oldTermID, true, nil, nil, r)
	}

	// Row 3: Crash after Phase: "intent".
	if op.Phase == SeatOpPhaseIntent {
		if hasWin && sameStringSet(liveTerms, boundTerms) {
			if !verifyGhosttyTargetPaneVacant(req.Context, ghosttyBackend, oldTermID, op.Handle, op.PriorTicket, req.Stop, &r) {
				return r
			}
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
			return rollbackRemoveGhosttyIntentUnderLease(req, ghosttyBackend, journal, windowID, boundTerms, oldTermID, r)
		}
		if oldLive > 0 {
			r.refuse("seat_leaf_moved", fmt.Sprintf("ghostty terminal %s moved outside bound window %s", oldTermID, windowID))
			return r
		}
		if !hasWin || !sameStringSet(liveTerms, siblingTerms) {
			r.refuse("layout_unverified", fmt.Sprintf("surviving siblings in ghostty window %s do not match baseline", windowID))
			return r
		}
		if !op.Dispatched {
			r.refuse("seat_remove_unfinished", fmt.Sprintf("ghostty terminal %s vanished before seat remove dispatched; inspect state before retrying", oldTermID))
			return r
		}
		// close-terminal was dispatched and succeeded before Phase: "mutated" was written.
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
		return finalizeRemoveGhosttySeatUnderLease(req, ghosttyBackend, journal, cand, windowID, siblingTerms, oldTermID, false, stopPlan, stopTargets, r)
	}

	// Row 7: Crash after Phase: "mutated" (OldResource globally absent, binding still Baseline).
	if oldLive > 0 {
		r.refuse("seat_leaf_moved", fmt.Sprintf("ghostty terminal %s still exists", oldTermID))
		return r
	}
	if !hasWin || !sameStringSet(liveTerms, siblingTerms) {
		r.refuse("layout_unverified", fmt.Sprintf("surviving siblings in ghostty window %s do not match baseline", windowID))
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
	return finalizeRemoveGhosttySeatUnderLease(req, ghosttyBackend, journal, *op.CandidateBinding, windowID, siblingTerms, oldTermID, false, stopPlan, stopTargets, r)
}

func rollbackRemoveGhosttyIntentUnderLease(req SeatRemoveRequest, ghosttyBackend *GhosttyBackend, journal LaunchJournal, windowID string, boundTerms []string, oldTermID string, r SeatReplaceResult) SeatReplaceResult {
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
	if _, _, ctxErr := verifyGhosttySeatContext(req.Context, ghosttyBackend, op.Baseline); ctxErr != nil {
		r.refuse("layout_changed", ctxErr.Error())
		return r
	}
	hasWin, liveTerms, invErr := inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
	if invErr != nil || !hasWin || !sameStringSet(liveTerms, boundTerms) {
		r.refuse("seat_remove_unfinished", "ghostty window state changed before clean rollback; rerun to inspect")
		return r
	}
	if !verifyGhosttyTargetPaneVacant(req.Context, ghosttyBackend, oldTermID, op.Handle, op.PriorTicket, req.Stop, &r) {
		return r
	}
	if err := verifyTicketMatchesPreflight(req.Root, op.Handle, op.PriorTicket); err != nil {
		r.refuse("seat_rollback_conflict", err.Error())
		return r
	}
	if err := ClearJournal(req.Root, lease, liveJournal); err != nil {
		r.refuse("journal_clear_failed", err.Error())
		return r
	}
	r.refuse("seat_op_aborted_clean", "previous ghostty seat remove attempt made no backend mutation and the journal was cleared cleanly; rerun amq launch seat remove")
	return r
}

func finalizeRemoveGhosttySeatUnderLease(req SeatRemoveRequest, ghosttyBackend *GhosttyBackend, journal LaunchJournal, cand BindingRecord, windowID string, siblingTerms []string, oldTermID string, expectPublished bool, stopPlan StopSeatPlan, stopTargets []LayoutCloseTarget, r SeatReplaceResult) SeatReplaceResult {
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
	if _, _, ctxErr := verifyGhosttySeatContext(req.Context, ghosttyBackend, op.Baseline); ctxErr != nil {
		r.refuse("layout_changed", ctxErr.Error())
		return r
	}
	if oldLive, cntErr := ghosttyBackend.countLiveTerminals(req.Context, []string{oldTermID}); cntErr != nil || oldLive > 0 {
		if cntErr == nil && oldLive > 0 {
			r.refuse("seat_leaf_moved", fmt.Sprintf("ghostty terminal %s still exists", oldTermID))
			return r
		}
		r.refuse("layout_changed", fmt.Sprintf("cannot confirm absence of ghostty terminal %s: %v", oldTermID, cntErr))
		return r
	}
	hasWin, liveTerms, invErr := inspectGhosttyWindowInventory(req.Context, ghosttyBackend, windowID)
	if invErr != nil || !hasWin || !sameStringSet(liveTerms, siblingTerms) {
		r.refuse("layout_changed", fmt.Sprintf("surviving siblings in ghostty window %s changed before finalization", windowID))
		return r
	}
	if !expectPublished {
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
	if op.Phase == SeatOpPhaseIntent {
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
