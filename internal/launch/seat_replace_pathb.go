package launch

import (
	"context"
	"errors"
	"fmt"
	"log"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// paneInspection reads a managed tmux pane's identity and liveness markers
// without requiring remain-on-exit (used by Path B for default tmux layouts).
func (b *TmuxBackend) paneInspection(ctx context.Context, pane string) (tmuxSeatView, error) {
	var v tmuxSeatView
	if !tmuxPaneID(pane) {
		return v, fmt.Errorf("invalid pane ID")
	}
	ctx, cancel := context.WithTimeout(ctx, backendCommandTimeout)
	defer cancel()
	out, err := b.run(ctx, b.args("display-message", "-p", "-t", pane,
		tmuxFormat("session_id", "window_id", "pane_id", "@amq_pane_agent", tmuxPaneNonceOption, tmuxSeatGenerationOption, "pid", "pane_pid", "pane_dead", "pane_dead_time", "start_time"))...)
	if err != nil {
		return v, err
	}
	return parseTmuxPaneInspectionLine(strings.TrimSuffix(out, "\n"), pane)
}

// recordedServerEnded reports proof that the tmux server in the binding does not
// answer and ended. A pane does not outlive its server.
func (b *TmuxBackend) recordedServerEnded(ctx context.Context, binding BindingRecord) bool {
	ctx, cancel := context.WithTimeout(ctx, backendCommandTimeout)
	defer cancel()
	out, err := b.run(ctx, b.args("list-panes", "-a", "-F", tmuxFormat("pid", "start_time", "pane_id"))...)
	gone, err := b.ownedPanesGone(binding, out, err)
	return err == nil && gone && tmuxServerEnded(binding)
}

// recordedPane reads a pane of the tmux server in the binding. Pane numbers
// restart with each server, so after the end of that server the same number is
// the pane of someone else.
func (b *TmuxBackend) recordedPane(ctx context.Context, binding BindingRecord, pane string) (tmuxSeatView, error) {
	v, err := b.paneInspection(ctx, pane)
	if err == nil && (strconv.Itoa(v.serverPID) != parseTmuxEpoch(binding) || v.epoch != tmuxServerStart(binding)) && b.recordedServerEnded(ctx, binding) {
		return tmuxSeatView{}, fmt.Errorf("pane %s ended with its tmux server", pane)
	}
	return v, err
}

// replacementPane is recordedPane with the session of the binding for a pane
// that is in that session.
func (b *TmuxBackend) replacementPane(ctx context.Context, binding BindingRecord, pane string) (tmuxSeatView, error) {
	v, err := b.recordedPane(ctx, binding, pane)
	if err != nil {
		return v, err
	}
	return b.inBoundSession(ctx, binding, v), nil
}

// inBoundSession names the session of the binding in v when the pane is in it.
// A pane is in each session of a group (tmux new-session -t), and tmux answers
// for the session that was used last. Commands that let tmux compare the session
// of a pane need the unchanged view.
func (b *TmuxBackend) inBoundSession(ctx context.Context, binding BindingRecord, v tmuxSeatView) tmuxSeatView {
	sessionID, _, err := parseTmuxSessionResource(binding)
	if err != nil || v.session == sessionID {
		return v
	}
	ctx, cancel := context.WithTimeout(ctx, backendCommandTimeout)
	defer cancel()
	out, err := b.run(ctx, b.args("list-panes", "-s", "-t", sessionID, "-F", tmuxFormat("pid", "start_time", "pane_id"))...)
	if err == nil && slices.Contains(strings.Split(strings.TrimSpace(out), "\n"), strings.Join([]string{strconv.Itoa(v.serverPID), v.epoch, v.pane}, tmuxFieldSeparator)) {
		v.session = sessionID
	}
	return v
}

func parseTmuxPaneInspectionLine(line, wantPane string) (tmuxSeatView, error) {
	var v tmuxSeatView
	f := strings.Split(line, tmuxFieldSeparator)
	if len(f) != 11 || !tmuxObjectID(f[0], '$') || !tmuxObjectID(f[1], '@') || !tmuxPaneID(f[2]) {
		return v, fmt.Errorf("managed pane identity unavailable")
	}
	if wantPane != "" && f[2] != wantPane {
		return v, fmt.Errorf("managed pane identity mismatch for %s", wantPane)
	}
	v = tmuxSeatView{session: f[0], window: f[1], pane: f[2], handle: f[3], layout: f[4], generation: f[5], epoch: f[10]}
	var err error
	v.serverPID, err = strconv.Atoi(f[6])
	if err != nil || v.serverPID <= 0 {
		return v, fmt.Errorf("missing server PID")
	}
	if _, err = strconv.ParseUint(v.epoch, 10, 64); err != nil {
		return v, fmt.Errorf("missing server start time")
	}
	switch f[8] {
	case "1":
		v.dead = true
		v.deadTime = strings.TrimSpace(f[9])
	case "0":
		v.panePID, err = strconv.Atoi(f[7])
		if err != nil || v.panePID <= 0 {
			return v, fmt.Errorf("missing pane PID")
		}
	default:
		return v, fmt.Errorf("unknown pane state %q", f[8])
	}
	return v, nil
}

func baselineSiblingPaneHandles(binding BindingRecord, targetHandle string) map[string]string {
	panes := make(map[string]string, len(binding.Resources.Resources))
	for _, res := range binding.Resources.Resources {
		if res.Agent == "" || res.Agent == targetHandle {
			continue
		}
		if paneID, ok := parseTmuxPaneResource(res.OpaqueID); ok {
			panes[paneID] = res.Agent
		}
	}
	return panes
}

type intentPaneInventory struct {
	matched    tmuxSeatView
	found      bool
	unmarked   []tmuxSeatView
	moved      []tmuxSeatView
	unexpected []string
}

// unmarkedPaneRemedy names each pane that runs the replacement without the
// complete AMQ marks, with the command that closes it.
func unmarkedPaneRemedy(binding BindingRecord, session, handle string, unmarked []tmuxSeatView) string {
	steps := make([]string, 0, len(unmarked)+1)
	for _, v := range unmarked {
		steps = append(steps, "tmux -S "+tmuxRemedyArg(strings.TrimPrefix(binding.InstanceIdentity, "tmux-socket:"))+" kill-pane -t "+v.pane)
	}
	steps = append(steps, seatAbandonCommand(session, handle))
	return fmt.Sprintf("replacement pane(s) %s for %s have no complete AMQ marks and cannot be used; to close them and settle target only (siblings stay untouched), run %s",
		formatMovedPanes(unmarked), handle, strings.Join(steps, " && "))
}

func seatAbandonCommand(session, handle string) string {
	return seatReplaceCommand(session, handle, false) + " --abandon-failed"
}

func formatMovedPanes(moved []tmuxSeatView) string {
	parts := make([]string, len(moved))
	for i, v := range moved {
		parts[i] = fmt.Sprintf("%s (session %s)", v.pane, v.session)
	}
	return strings.Join(parts, ", ")
}

// inspectServerPanesForIntent positively inspects the bound tmux server
// during Phase: "intent" recovery. Zero backend effect is established ONLY
// when that server is proved ended, or when a server-wide list-panes succeeds,
// every pane parses cleanly for the bound server identity, no pane anywhere on
// the server matches the replacement nonce or target seat layout, and every
// pane in the bound session belongs strictly to another agent of the team. The
// session of the team can be gone. tmux lists a pane once for each session of a
// group; it is one pane, and it is in the bound session when one line says so.
//
// The start command of a replacement pane carries the replacement nonce. tmux
// sets it when it creates the pane and keeps it through every move, so it finds
// a pane that has no marks yet. Only a respawn-pane with another command
// changes it, and that ends the program that AMQ started.
func (b *TmuxBackend) inspectServerPanesForIntent(ctx context.Context, binding BindingRecord, sessionID, sessionName, handle, seatNonce string) (intentPaneInventory, error) {
	var inv intentPaneInventory
	if !validUUID(seatNonce) {
		return inv, fmt.Errorf("invalid replacement nonce")
	}
	wantEpoch, wantStarted := parseTmuxEpoch(binding), tmuxServerStart(binding)
	if !positiveTmuxNumber(wantEpoch) || !positiveTmuxNumber(wantStarted) {
		return inv, errOwnedPaneIdentityUnavailable
	}
	if b.recordedServerEnded(ctx, binding) {
		return inv, nil
	}
	ctx, cancel := context.WithTimeout(ctx, backendCommandTimeout)
	defer cancel()
	if err := b.checkBindingEpoch(ctx, binding); errors.Is(err, errTmuxServerEpochMismatch) {
		return inv, otherTmuxServer(binding)
	} else if err != nil {
		return inv, fmt.Errorf("cannot verify the tmux server for intent recovery: %w", err)
	}
	if _, err := b.hasSession(ctx, sessionName); err != nil {
		return inv, fmt.Errorf("cannot verify tmux session %s for intent recovery: %w", sessionName, err)
	}
	out, err := b.run(ctx, b.args("list-panes", "-a", "-F",
		tmuxFormat("session_id", "window_id", "pane_id", "@amq_pane_agent", tmuxPaneNonceOption, tmuxSeatGenerationOption, "pid", "pane_pid", "pane_dead", "pane_dead_time", "start_time", "m:*"+seatNonce+"*,#{pane_start_command}"))...)
	if err != nil {
		return inv, fmt.Errorf("cannot read tmux server pane inventory: %w", err)
	}
	type listedPane struct {
		tmuxSeatView
		started bool // the start command has the replacement nonce
	}
	var panes []listedPane
	for _, raw := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		cut := strings.LastIndex(raw, tmuxFieldSeparator)
		if cut < 0 || raw[cut+1:] != "0" && raw[cut+1:] != "1" {
			return inv, fmt.Errorf("unreadable start command in tmux pane inventory")
		}
		v, pErr := parseTmuxPaneInspectionLine(raw[:cut], "")
		if pErr != nil {
			return inv, fmt.Errorf("unreadable tmux pane inventory line: %w", pErr)
		}
		if strconv.Itoa(v.serverPID) != wantEpoch || v.epoch != wantStarted {
			return inv, fmt.Errorf("tmux server identity mismatch during intent recovery")
		}
		listed := listedPane{v, raw[cut+1:] == "1"}
		if i := slices.IndexFunc(panes, func(p listedPane) bool { return p.pane == v.pane }); i < 0 {
			panes = append(panes, listed)
		} else if v.session == sessionID {
			panes[i] = listed
		}
	}
	siblings := baselineSiblingPaneHandles(binding, handle)
	seenSiblings := make(map[string]bool, len(siblings))
	for _, p := range panes {
		v := p.tmuxSeatView
		if sibHandle, isSib := siblings[v.pane]; isSib {
			if v.handle == sibHandle && v.layout == binding.LaunchNonce {
				seenSiblings[v.pane] = true
				continue
			}
			inv.unexpected = append(inv.unexpected, v.pane)
			continue
		}
		if p.started && (v.handle != handle || v.layout != binding.LaunchNonce || v.generation != seatNonce) {
			inv.unmarked = append(inv.unmarked, v)
			continue
		}
		if v.generation == seatNonce || (v.layout == binding.LaunchNonce && v.handle == handle) {
			if v.session != sessionID {
				inv.moved = append(inv.moved, v)
				continue
			}
			if v.handle == handle && v.layout == binding.LaunchNonce && v.generation == seatNonce {
				if inv.found {
					return inv, fmt.Errorf("multiple tmux panes matched replacement nonce %s for %s", seatNonce, handle)
				}
				inv.matched = v
				inv.found = true
				continue
			}
			inv.unexpected = append(inv.unexpected, v.pane)
			continue
		}
		if v.session == sessionID && (v.handle == "" || v.layout != binding.LaunchNonce) {
			inv.unexpected = append(inv.unexpected, v.pane)
		}
	}
	for pane, sibling := range siblings {
		if seenSiblings[pane] {
			continue
		}
		// A pane that is gone from this tmux server ended with its program.
		if present, err := b.verifyPaneAbsentGlobally(ctx, binding, pane); err != nil || present {
			return inv, fmt.Errorf("tmux server inventory omitted the pane %s of %s in session %s", pane, sibling, sessionName)
		}
	}
	return inv, nil
}

// createReplacementWindow opens one replacement window in an existing
// session-owned tmux layout and stamps its ownership and replacement nonce.
func (b *TmuxBackend) createReplacementWindow(ctx context.Context, binding BindingRecord, sessionID, sessionName string, agent AgentPlan, title, seatNonce, cmd string, recoverExited bool, crashHook func(string) error) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, backendCommandTimeout)
	defer cancel()
	if err := b.validateJoinSession(ctx, binding, sessionID, sessionName); err != nil {
		return "", "", err
	}
	created, err := b.run(ctx, b.args("new-window", "-d", "-P", "-F", tmuxFormat("window_id", "pane_id"),
		"-t", sessionID, "-n", title, cmd)...)
	if err != nil {
		return "", "", fmt.Errorf("create replacement tmux window for %s: %w", agent.Handle, err)
	}
	fields := strings.Split(strings.TrimSpace(created), tmuxFieldSeparator)
	if len(fields) != 2 || !tmuxObjectID(fields[0], '@') || !tmuxPaneID(fields[1]) {
		return "", "", fmt.Errorf("tmux returned no window identity for %s", agent.Handle)
	}
	windowID, paneID := fields[0], fields[1]
	if err := callCrashHook(crashHook, "seat_pathb_window_unmarked"); err != nil {
		return "", "", err
	}
	if err := b.validateJoinSession(ctx, binding, sessionID, sessionName); err != nil {
		return "", "", err
	}
	if err := b.markWindow(ctx, windowID, agent.Handle); err != nil {
		return "", "", err
	}
	if err := b.validateJoinSession(ctx, binding, sessionID, sessionName); err != nil {
		return "", "", err
	}
	if err := b.markPane(ctx, paneID, agent, binding.LaunchNonce, recoverExited); err != nil {
		return "", "", err
	}
	if !recoverExited {
		if _, err := b.run(ctx, b.args("set-option", "-p", "-t", paneID, tmuxSeatGenerationOption, seatNonce)...); err != nil {
			return "", "", fmt.Errorf("mark replacement pane generation for %s: %w", agent.Handle, err)
		}
	}
	return windowID, paneID, nil
}

func buildPathBCandidateBinding(baseline BindingRecord, handle, targetRev, newPaneID string) BindingRecord {
	cand := baseline
	cand.Revision = targetRev
	updated := make([]ResourceIdentity, len(baseline.Resources.Resources))
	for i, res := range baseline.Resources.Resources {
		if res.Agent == handle {
			res.OpaqueID = tmuxPaneResource(newPaneID)
		}
		updated[i] = res
	}
	cand.Resources = ResourceIdentitySet{Version: baseline.Resources.Version, Resources: updated}
	return cand
}

func newPathBSeatOpJournal(req SeatReplaceRequest, baseline BindingRecord, priorTicket *ExecutionTicket, priorConv *ConversationRecord, seatNonce, targetRev, oldResource, trustDigest string) (LaunchJournal, error) {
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
		LaunchNonce:      seatNonce,
		CreatedAt:        time.Now().UTC(),
		SeatOp: &SeatOpIntent{
			Operation:         SeatOpReplace,
			Handle:            req.Handle,
			Phase:             SeatOpPhaseIntent,
			Baseline:          baseline,
			PriorTicket:       priorTicket,
			PriorConversation: priorConv,
			TargetRevision:    targetRev,
			SeatNonce:         seatNonce,
			OldResource:       oldResource,
			TrustDigest:       trustDigest,
			KeepConversation:  req.KeepConversation,
		},
	}, nil
}

// replaceAbsentTmuxSeat executes Path B of `amq launch seat replace` for a
// globally absent tmux pane inside a session-owned tmux layout (remain-on-exit off).
func replaceAbsentTmuxSeat(req SeatReplaceRequest, tmuxBackend *TmuxBackend, binding BindingRecord, sessionID, sessionName string, targetRes ResourceIdentity, oldPaneID string, priorTicket ExecutionTicket, hasPriorTicket bool, r SeatReplaceResult) SeatReplaceResult {
	if err := tmuxBackend.validateJoinSession(req.Context, binding, sessionID, sessionName); err != nil {
		r.refuse("seat_terminal_absent", fmt.Sprintf("tmux session %s for %s is absent or changed (%v); run amq launch or amq launch close", sessionName, req.Handle, err))
		return r
	}
	if err := verifySiblingsPresentInTmux(req.Context, tmuxBackend, binding, req.Handle); err != nil {
		r.refuse("layout_unverified", err.Error())
		return r
	}

	// Prove any previously recorded target seat processes are exited.
	if hasPriorTicket {
		for _, holder := range priorTicket.seatProcesses() {
			state, why := InspectHolder(holder)
			if state == LeaseStale {
				continue
			}
			if state == LeaseValid {
				reason := "seat_live_or_unverified"
				if req.Stop {
					reason = StopLiveSeatReason(priorTicket.Provider)
				}
				r.Target.StopSeam = "none"
				r.Target.StopState = "still_running"
				r.refuse(reason, fmt.Sprintf("seat %s pid %d process is still live (%s); exit it gracefully before replacing", req.Handle, holder.PID, why))
				return r
			}
			r.Target.StopState = "unknown"
			r.refuse("seat_ownership_unverified", fmt.Sprintf("seat %s pid %d process state could not be verified (%s)", req.Handle, holder.PID, why))
			return r
		}
	}

	// Build fresh plan + verify session-scoped declaration trust before acquiring mutation locks.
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
	allFreshPlan, plannedTarget, freshDigest, authSnapshot, planReason, planErr := buildSeatReplaceFreshPlan(req, req.Config, amqExecutable, seatNonce)
	if planErr != nil {
		if planReason == "" {
			planReason = "seat_plan_failed"
		}
		r.refuse(planReason, planErr.Error())
		return r
	}
	r.TrustDigest = freshDigest
	r.Warning = plannedTarget.plan.SeatStatusWarning
	r.Target.ConversationDisposition = "fresh"
	if req.KeepConversation {
		r.Target.ConversationDisposition = string(DispositionResumed)
		if !hasPriorTicket {
			r.refuse("ticket_unverified", "a previous execution ticket is required to compare a resumed seat")
			return r
		}
		req.KeepConversationPrevious = &priorTicket
		// The pane is gone and each recorded process is proven stale.
		req.keepConversationAllowDeclaredModel = true
		if err := validateKeepConversationPreflight(&req, priorTicket, plannedTarget); err != nil {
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

	// Plan --stop (leftover wake retirement) or verify target vacancy.
	var priorTicketPtr *ExecutionTicket
	if hasPriorTicket {
		pt := priorTicket
		priorTicketPtr = &pt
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
		r.Target.Resource = ""
		r.Outcome = "would_replace"
		r.Reason = "would_replace"
		r.ExitCode = 0
		r.ActionRequired = false
		r.Remedy = nil
		return r
	}

	// Acquire session lease and sorted handle locks for all bound seats.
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
	if err := lease.LockHandles(boundHandlesSorted(binding)...); err != nil {
		r.refuse("handle_lock_unavailable", err.Error())
		return r
	}

	// Revalidate under the lease before any mutation.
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
	if moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(req.Context, binding, oldPaneID); absErr != nil || moved {
		r.refuse("seat_state_changed", fmt.Sprintf("pane %s state changed before replacement window creation", oldPaneID))
		return r
	}
	if err := tmuxBackend.validateJoinSession(req.Context, binding, sessionID, sessionName); err != nil {
		r.refuse("layout_changed", err.Error())
		return r
	}
	if err := verifySiblingsPresentInTmux(req.Context, tmuxBackend, binding, req.Handle); err != nil {
		r.refuse("layout_changed", err.Error())
		return r
	}

	// Re-read declaration & re-verify authority snapshot under the lease.
	reloadedCfg, targetPlanned, reloadedAMQ, authReason, authErr := reloadAndVerifySeatAuth(req, seatNonce, freshDigest, authSnapshot, &r)
	if authErr != nil {
		r.refuse(authReason, authErr.Error())
		return r
	}
	r.SeatGeneration = seatNonce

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
		if _, _, ok := preflightTargetVacancyOrStop(req, binding, req.Handle, targetRes.OpaqueID, priorTicketPtr, &r); !ok {
			return r
		}
	}

	// Snapshot prior conversation & prior ticket, then persist Phase: "intent" journal BEFORE any write.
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
	if err := callCrashHook(req.CrashHook, "seat_pathb_intent_written"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Stage nonce-matched CapturePending conversation and ExecutionPending ticket.
	pendingConv := targetPlanned.record
	if err := writeReplacementConversation(req, lease, pendingConv); err != nil {
		r.refuse("conversation_write_failed", err.Error())
		return r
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
	replacementTicket, err := plannedExecutionTicket(reconcileReq, targetPlanned, reloadedAMQ, LauncherTMux, binding.Profile)
	if err != nil {
		r.refuse("ticket_build_failed", err.Error())
		return r
	}
	replacementTicket.RecoverExitedSeat = reloadedCfg.RecoverExitedSeats
	if err := WriteExecutionTicket(req.Root, lease, replacementTicket); err != nil {
		r.refuse("ticket_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_pathb_staged"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	replacementTitle, titleErr := titleForPlanned(req.Session, targetPlanned)
	if titleErr != nil {
		log.Printf("seat title construction failed; using handle-only title: %v", titleErr)
		replacementTitle = boundedTitlePart(targetPlanned.plan.Handle)
	}

	if !writeSeatReplaceTrust(req, &r) {
		return r
	}
	// Mark dispatch in the intent journal BEFORE invoking tmux new-window so a
	// crash during or after creation cannot be mistaken for a pre-dispatch no-op
	// even if an unmarked pane was moved outside the bound session.
	journal.SeatOp.Dispatched = true
	if err := WriteJournal(req.Root, lease, journal); err != nil {
		r.refuse("journal_write_failed", err.Error())
		return r
	}

	// Create and mark the replacement window in the bound tmux session.
	cmd := agentCommand(CreateRequest{AMQPath: reloadedAMQ, Root: req.Root}, targetPlanned.plan)
	_, newPaneID, createErr := tmuxBackend.createReplacementWindow(req.Context, binding, sessionID, sessionName, targetPlanned.plan, replacementTitle, seatNonce, cmd, reloadedCfg.RecoverExitedSeats, req.CrashHook)
	if createErr != nil {
		r.refuse("seat_replace_indeterminate", fmt.Sprintf("tmux did not confirm replacement window creation for %s: %v; rerun %s --dry-run", req.Handle, createErr, req.command()))
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_pathb_window_created"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Persist Phase: "mutated" with NewResource and CandidateBinding before releasing lease.
	cand := buildPathBCandidateBinding(binding, req.Handle, targetRev, newPaneID)
	journal.Phase = JournalCreated
	journal.SeatOp.Phase = SeatOpPhaseMutated
	journal.SeatOp.NewResource = tmuxPaneResource(newPaneID)
	journal.SeatOp.CandidateBinding = &cand
	if err := WriteJournal(req.Root, lease, journal); err != nil {
		r.refuse("journal_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_pathb_mutated"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Release lease so amq __launch-exec can acquire its execution lease and acknowledge.
	leaseReleased = true
	if err := lease.Release(); err != nil {
		r.refuse("lease_release_failed", err.Error())
		return r
	}
	return finishPathBSeatReplacement(req, tmuxBackend, journal, newPaneID, pendingConv, r)
}

func finishPathBSeatReplacement(req SeatReplaceRequest, tmuxBackend *TmuxBackend, journal LaunchJournal, newPaneID string, pendingConv ConversationRecord, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	r.SeatGeneration = op.SeatNonce
	r.Target.Resource = op.NewResource
	sessionID, _, sessErr := parseTmuxSessionResource(op.Baseline)
	if sessErr != nil {
		r.refuse("invalid_bound_resource", sessErr.Error())
		return r
	}

	timeout := tmuxBackend.healthTimeout
	if timeout <= 0 {
		timeout = backendHealthTimeout
	}
	ctx, cancel := context.WithTimeout(req.Context, timeout)
	defer cancel()
	exitedAfterAck := false
	for {
		ticket, tErr := LoadExecutionTicket(req.Root, op.Handle)
		pv, pErr := tmuxBackend.replacementPane(ctx, op.Baseline, newPaneID)
		if tErr == nil && ticket.LaunchNonce == op.SeatNonce {
			dead := pErr == nil && pv.dead
			if pErr != nil {
				if moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(ctx, op.Baseline, newPaneID); absErr == nil && !moved {
					dead = true
				}
			}
			if executionProviderReadyForState(ticket, dead) {
				if ticket.TmuxPane != nil && (ticket.TmuxPane.LayoutNonce != op.Baseline.LaunchNonce || ticket.TmuxPane.Pane != newPaneID) {
					r.refuse("seat_replace_unconfirmed", "replacement execution ticket tmux anchor does not match replacement pane")
					return r
				}
				if pErr == nil && pv.session == sessionID && pv.generation == op.SeatNonce && pv.handle == op.Handle && pv.layout == op.Baseline.LaunchNonce {
					if !pv.dead {
						holder := ticket.SeatExecHolder()
						if holder == nil {
							holder = ticket.ProviderProcess
						}
						holderOK := holder == nil
						if holder != nil {
							hs, _ := InspectHolder(*holder)
							holderOK = hs == LeaseValid
						}
						if holderOK {
							if req.CheckSeatRuntime == nil {
								break
							}
							if _, rtErr := req.CheckSeatRuntime(ticket, SeatReplacement); rtErr == nil {
								break
							}
						}
					} else {
						exitedAfterAck = true
						break
					}
				} else if pErr != nil {
					if moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(ctx, op.Baseline, newPaneID); absErr == nil && !moved {
						exitedAfterAck = true
						break
					}
				}
			} else if pErr == nil && pv.generation == op.SeatNonce && pv.dead {
				r.refuse("seat_replace_exited_unconfirmed",
					fmt.Sprintf("replacement pane %s exited before acknowledgement (ticket=%s); inspect pane %s and run amq launch seat replace --session %s --handle %s --abandon-failed if unprogressed",
						newPaneID, ticket.State, newPaneID, req.Session, op.Handle))
				return r
			} else if pErr != nil {
				if moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(ctx, op.Baseline, newPaneID); absErr == nil && !moved {
					r.refuse("seat_replace_exited_unconfirmed",
						fmt.Sprintf("replacement pane %s vanished before acknowledgement (ticket=%s); rerun %s to settle absent",
							newPaneID, ticket.State, req.command()))
					return r
				}
			}
		}
		if sleepContext(ctx, backendHealthPoll) != nil {
			r.refuse("seat_replace_unconfirmed",
				fmt.Sprintf("replacement in pane %s did not acknowledge within %s; rerun %s",
					newPaneID, timeout, req.command()))
			return r
		}
	}

	return publishPathBSeatReplacement(req, tmuxBackend, journal, newPaneID, pendingConv, exitedAfterAck, r)
}

func publishPathBSeatReplacement(req SeatReplaceRequest, tmuxBackend *TmuxBackend, journal LaunchJournal, newPaneID string, pendingConv ConversationRecord, exitedAfterAck bool, r SeatReplaceResult) SeatReplaceResult {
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
	sessionID, sessionName, sessErr := parseTmuxSessionResource(op.Baseline)
	if sessErr != nil {
		r.refuse("invalid_bound_resource", sessErr.Error())
		return r
	}
	ticket, tErr := LoadExecutionTicket(req.Root, op.Handle)
	if tErr != nil || ticket.LaunchNonce != op.SeatNonce || !executionProviderReadyForState(ticket, exitedAfterAck) {
		r.refuse("seat_replace_unconfirmed", "replacement execution ticket is not acknowledged")
		return r
	}
	if ticket.TmuxPane != nil && (ticket.TmuxPane.LayoutNonce != op.Baseline.LaunchNonce || ticket.TmuxPane.Pane != newPaneID || ticket.TmuxPane.Session != sessionID) {
		r.refuse("seat_replace_unconfirmed", "replacement execution ticket tmux anchor does not match replacement pane")
		return r
	}
	// Validate pane session ownership, markers, and sibling layout BEFORE writing
	// ticket metadata, conversation, or binding; preserve journal on any drift.
	pv, pErr := tmuxBackend.replacementPane(req.Context, op.Baseline, newPaneID)
	if pErr == nil {
		if pv.session != sessionID {
			r.refuse("seat_leaf_moved", fmt.Sprintf("replacement pane %s moved outside bound tmux session %s (now in %s)", newPaneID, sessionName, pv.session))
			return r
		}
		if pv.generation != op.SeatNonce || pv.handle != op.Handle || pv.layout != op.Baseline.LaunchNonce ||
			strconv.Itoa(pv.serverPID) != parseTmuxEpoch(op.Baseline) || pv.epoch != tmuxServerStart(op.Baseline) {
			r.refuse("seat_replace_unconfirmed", "replacement pane generation is unconfirmed")
			return r
		}
		if pv.dead {
			exitedAfterAck = true
		}
	} else {
		if moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(req.Context, op.Baseline, newPaneID); absErr != nil || moved {
			if absErr == nil && moved {
				r.refuse("seat_leaf_moved", fmt.Sprintf("replacement pane %s moved outside bound tmux session %s", newPaneID, sessionName))
				return r
			}
			r.refuse("seat_replace_unconfirmed", "replacement pane identity could not be verified")
			return r
		}
		exitedAfterAck = true
	}
	if err := verifySiblingsPresentInTmux(req.Context, tmuxBackend, op.Baseline, op.Handle); err != nil {
		r.refuse("layout_changed", err.Error())
		return r
	}
	if ticket.SeatLayoutNonce != op.Baseline.LaunchNonce || ticket.SeatResource != op.NewResource {
		ticket.SeatLayoutNonce = op.Baseline.LaunchNonce
		ticket.SeatResource = op.NewResource
		if err := writeExecutionTicket(req.Root, publish, ticket, false); err != nil {
			r.refuse("ticket_write_failed", err.Error())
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

	// Publish CandidateBinding (with NewResource and rotated Revision) if not already written.
	if !reflect.DeepEqual(current, cand) {
		if err := WriteBinding(req.Root, publish, cand); err != nil {
			r.refuse("binding_write_failed", err.Error())
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_pathb_binding_published"); err != nil {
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
	titleCtx, titleCancel := titleContext(req.Context)
	defer titleCancel()
	if windowID, titleErr := tmuxBackend.paneWindowID(titleCtx, newPaneID); titleErr == nil {
		tmuxBackend.protectWindowTitle(titleCtx, windowID)
	} else if pErr == nil {
		log.Printf("tmux replacement window lookup failed; title may change: %v", titleErr)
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

func resumePathBSeatReplace(req SeatReplaceRequest, journal LaunchJournal, r SeatReplaceResult) SeatReplaceResult {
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

	tmuxBackend, ok := req.Backends[LauncherTMux].(*TmuxBackend)
	if !ok || tmuxBackend == nil {
		r.refuse("backend_unsupported", "tmux backend is unavailable")
		return r
	}
	if err := tmuxBackend.validateBindingContext(op.Baseline); err != nil {
		r.refuse("backend_unverified", err.Error())
		return r
	}
	sessionID, sessionName, sessErr := parseTmuxSessionResource(op.Baseline)
	if sessErr != nil {
		r.refuse("invalid_bound_resource", sessErr.Error())
		return r
	}
	oldPaneID, ok := parseTmuxPaneResource(op.OldResource)
	if !ok {
		r.refuse("invalid_bound_resource", fmt.Sprintf("invalid old resource %q in seat journal", op.OldResource))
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

	if err := verifySiblingsPresentInTmux(req.Context, tmuxBackend, op.Baseline, op.Handle); err != nil {
		r.refuse("layout_unverified", err.Error())
		return r
	}

	// Row 1: Crash after WriteBinding published CandidateBinding and before ClearJournal.
	if isPublished {
		if req.AbandonFailed {
			r.refuse("seat_replace_progressed_evidence", "replacement binding is already published; run "+req.command()+" to finalize")
			return r
		}
		newPaneID, ok := parseTmuxPaneResource(op.NewResource)
		if !ok {
			r.refuse("invalid_bound_resource", fmt.Sprintf("invalid new resource %q in seat journal", op.NewResource))
			return r
		}
		ticket, hasTicket, tErr := loadOptionalExecutionTicket(req.Root, op.Handle)
		if tErr != nil || !hasTicket || ticket.LaunchNonce != op.SeatNonce {
			r.refuse("seat_replace_unfinished", "published seat replacement ticket has no execution evidence; inspect execution state")
			return r
		}
		exitedAfterAck := false
		if pv, pErr := tmuxBackend.replacementPane(req.Context, op.Baseline, newPaneID); pErr == nil {
			if pv.session != sessionID {
				r.refuse("seat_leaf_moved", fmt.Sprintf("published replacement pane %s moved outside bound tmux session %s (now in %s)", newPaneID, sessionName, pv.session))
				return r
			}
			if pv.generation != op.SeatNonce || pv.handle != op.Handle || pv.layout != op.Baseline.LaunchNonce {
				r.refuse("seat_replace_unfinished", "published replacement pane identity does not match journal")
				return r
			}
			exitedAfterAck = pv.dead
		} else {
			if moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(req.Context, op.Baseline, newPaneID); absErr != nil || moved {
				r.refuse("seat_replace_unfinished", "published replacement pane identity could not be verified")
				return r
			}
			exitedAfterAck = true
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
		return publishPathBSeatReplacement(req, tmuxBackend, journal, newPaneID, pendingConv, exitedAfterAck, r)
	}

	// Determine whether a replacement pane exists (either from Phase: "mutated" or
	// discovered in tmux after a crash between new-window and Phase: "mutated" write).
	newPaneID := ""
	discoveredFromIntent := false
	if op.Phase == SeatOpPhaseIntent {
		held := launchLeaseHeld(req)
		inv, fErr := tmuxBackend.inspectServerPanesForIntent(req.Context, op.Baseline, sessionID, sessionName, op.Handle, op.SeatNonce)
		if fErr != nil {
			r.refuse("seat_replace_unfinished", fErr.Error())
			return r
		}
		if !inv.found && held != "" {
			// The holder can still be about to open or mark the pane.
			r.refuse("lease_unavailable", held)
			return r
		}
		if len(inv.unmarked) > 0 {
			r.refuse("seat_replace_unfinished", unmarkedPaneRemedy(op.Baseline, req.Session, op.Handle, inv.unmarked))
			return r
		}
		if len(inv.moved) > 0 {
			if len(inv.moved) == 1 {
				r.Target.Resource = tmuxPaneResource(inv.moved[0].pane)
			}
			r.refuse("seat_leaf_moved", fmt.Sprintf("replacement pane(s) %s for %s exist outside bound tmux session %s; inspect and reconcile before retrying", formatMovedPanes(inv.moved), op.Handle, sessionName))
			return r
		}
		if len(inv.unexpected) > 0 {
			r.refuse("seat_replace_unfinished", fmt.Sprintf("unmarked or unexpected tmux pane(s) %s exist in session %s; cannot prove zero effect — inspect and close them before retrying", strings.Join(inv.unexpected, ", "), sessionName))
			return r
		}
		if inv.found {
			newPaneID = inv.matched.pane
			discoveredFromIntent = true
			r.Target.Resource = tmuxPaneResource(newPaneID)
		}
		if !discoveredFromIntent && op.Dispatched {
			// No pane of the server runs the replacement, so the attempt ended.
			// Its program binds a pane to the ticket only when the marks are
			// complete; then the pane id is known and the ticket decides below.
			ticket, hasTicket, tErr := loadOptionalExecutionTicket(req.Root, op.Handle)
			if tErr != nil {
				r.refuse("ticket_unverified", tErr.Error())
				return r
			}
			if hasTicket && ticket.LaunchNonce == op.SeatNonce && ticket.TmuxPane != nil {
				newPaneID = ticket.TmuxPane.Pane
				discoveredFromIntent = true
				r.Target.Resource = tmuxPaneResource(newPaneID)
			} else if req.AbandonFailed {
				return settleFailedPathBSeat(req, tmuxBackend, journal, "", nil, ticket, hasTicket, SeatSettlementAbandon, r)
			} else {
				r.refuse("seat_replace_unfinished", fmt.Sprintf("the replacement for %s has no pane; run %s to settle target only (siblings stay untouched)", op.Handle, seatAbandonCommand(req.Session, op.Handle)))
				return r
			}
		}
		if !discoveredFromIntent {
			// Row 2: Pre-dispatch crash after Phase: "intent" with zero backend effect proven.
			if moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(req.Context, op.Baseline, oldPaneID); absErr != nil || moved {
				r.refuse("seat_replace_unfinished", fmt.Sprintf("old pane %s is not confirmed globally absent during intent rollback", oldPaneID))
				return r
			}
			if req.AbandonFailed {
				r.refuse("no_failed_replace_to_abandon", "prior attempt created no replacement window; run "+req.command()+" to roll back cleanly")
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
			return rollbackPathBIntent(req, tmuxBackend, journal, sessionID, sessionName, oldPaneID, r)
		}
	} else {
		var ok bool
		newPaneID, ok = parseTmuxPaneResource(op.NewResource)
		if !ok {
			r.refuse("invalid_bound_resource", fmt.Sprintf("invalid new resource %q in seat journal", op.NewResource))
			return r
		}
	}

	// Inspect the replacement pane (live, dead retained, or globally absent).
	pv, pErr := tmuxBackend.replacementPane(req.Context, op.Baseline, newPaneID)
	if pErr == nil && pv.session != sessionID {
		r.refuse("seat_leaf_moved", fmt.Sprintf("replacement pane %s moved outside bound tmux session %s (now in %s)", newPaneID, sessionName, pv.session))
		return r
	}
	if pErr == nil && !pv.dead && pv.generation == op.SeatNonce && pv.handle == op.Handle && pv.layout == op.Baseline.LaunchNonce {
		// Row 3: Replacement window is live at SeatNonce (resume verification without spawning a second window).
		if req.AbandonFailed {
			r.Target.StopState = "still_running"
			r.refuse("seat_live_or_unverified", fmt.Sprintf("replacement pane %s is still live; --abandon-failed never kills a live seat", newPaneID))
			return r
		}
		amqExecutable, err := resolveLaunchAMQExecutable(req.AMQPath, req.ProjectRoot)
		if err != nil {
			r.refuse("amq_executable_unverified", err.Error())
			return r
		}
		_, _, freshDigest, _, _, planErr := buildSeatReplaceFreshPlan(req, req.Config, amqExecutable, op.SeatNonce)
		if planErr != nil || freshDigest != op.TrustDigest {
			r.refuse("launch_authority_changed", "outstanding replacement differs from the current declaration; restore .amq/launch.json before resuming verification")
			return r
		}
		if trusted, tErr := isSeatReplaceDigestTrusted(req.TrustStore, op.TrustDigest); tErr != nil || !trusted {
			r.refuse("untrusted_config_digest", "outstanding replacement is no longer trusted; confirm trust before resuming verification")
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
		if discoveredFromIntent {
			promoted, pOk := promoteDiscoveredPathBJournal(req, journal, newPaneID, &r)
			if !pOk {
				return r
			}
			journal = promoted
		}
		pendingConv, convErr := replacementConversation(req, "", op.SeatNonce)
		if convErr != nil {
			r.refuse("conversation_unreadable", convErr.Error())
			return r
		}
		return finishPathBSeatReplacement(req, tmuxBackend, journal, newPaneID, pendingConv, r)
	}

	var deadView *tmuxSeatView
	if pErr == nil {
		if !pv.dead || pv.generation != op.SeatNonce || pv.handle != op.Handle || pv.layout != op.Baseline.LaunchNonce ||
			strconv.Itoa(pv.serverPID) != parseTmuxEpoch(op.Baseline) {
			r.refuse("seat_replace_unfinished", fmt.Sprintf("replacement pane %s is in an unexpected state; inspect before retrying", newPaneID))
			return r
		}
		v := pv
		deadView = &v
	} else {
		moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(req.Context, op.Baseline, newPaneID)
		if absErr != nil {
			r.refuse("seat_ownership_unverified", fmt.Sprintf("cannot verify pane %s absence: %v", newPaneID, absErr))
			return r
		}
		if moved {
			r.refuse("seat_leaf_moved", fmt.Sprintf("pane %s is still live outside its bound container", newPaneID))
			return r
		}
	}

	// Replacement pane is dead retained or globally absent: classify ticket + conversation jointly.
	ticket, hasTicket, tErr := loadOptionalExecutionTicket(req.Root, op.Handle)
	if tErr != nil {
		r.refuse("ticket_unverified", tErr.Error())
		return r
	}
	if hasTicket && ticket.LaunchNonce == op.SeatNonce && executionProviderExitedProven(ticket) {
		if req.AbandonFailed {
			r.refuse("seat_replace_progressed_evidence", "replacement already acknowledged its conversation; run "+req.command()+" to finalize")
			return r
		}
		if req.DryRun {
			r.refuse("seat_replace_exited_after_ack", "replacement acknowledged its new conversation and then exited; rerun apply to finalize binding revision and clear the journal")
			return r
		}
		if discoveredFromIntent {
			promoted, pOk := promoteDiscoveredPathBJournal(req, journal, newPaneID, &r)
			if !pOk {
				return r
			}
			journal = promoted
		}
		pendingConv, convErr := replacementConversation(req, "", op.SeatNonce)
		if convErr != nil {
			r.refuse("conversation_unreadable", convErr.Error())
			return r
		}
		return publishPathBSeatReplacement(req, tmuxBackend, journal, newPaneID, pendingConv, true, r)
	}

	if deadView != nil && !req.AbandonFailed {
		remedy := fmt.Sprintf("replacement pane %s exited unconfirmed", newPaneID)
		if hasTicket && seatTicketAbandonable(ticket, op.SeatNonce) {
			remedy += fmt.Sprintf("; inspect pane %s and run amq launch seat replace --session %s --handle %s --abandon-failed to settle target only (siblings stay untouched)", newPaneID, req.Session, op.Handle)
		} else {
			remedy += "; inspect preserved evidence and conversation before reconciling"
		}
		r.refuse("seat_replace_exited_unconfirmed", remedy)
		return r
	}

	disposition := SeatSettlementSettleAbsent
	if req.AbandonFailed {
		disposition = SeatSettlementAbandon
	}
	return settleFailedPathBSeat(req, tmuxBackend, journal, newPaneID, deadView, ticket, hasTicket, disposition, r)
}

// launchLeaseHeld says what to do while another command holds the launch lease
// of the session, or its holder cannot be verified. It is empty for a free lease.
func launchLeaseHeld(req SeatReplaceRequest) string {
	lease, err := inspectLeaseLocked(req.Root)
	switch {
	case err == nil && (lease.State == LeaseStale || lease.State == LeaseMissing):
		return ""
	case err == nil && lease.State == LeaseValid:
		return fmt.Sprintf("another amq command (process %d) holds the launch lease of session %s; wait until it ends, then run this command again", lease.Holder.PID, req.Session)
	default:
		return "inspect the current launch lease before retrying"
	}
}

func verifyPathBIntentRollbackAdmissible(root *fsq.DeliveryRoot, op *SeatOpIntent) error {
	ticket, hasTicket, err := loadOptionalExecutionTicket(root, op.Handle)
	if err != nil {
		return err
	}
	if hasTicket {
		matchesPrior := op.PriorTicket != nil && reflect.DeepEqual(ticket, *op.PriorTicket)
		matchesPending := ticket.LaunchNonce == op.SeatNonce && ticket.State == ExecutionPending
		if !matchesPrior && !matchesPending {
			return fmt.Errorf("execution ticket for %s progressed beyond staged pending", op.Handle)
		}
	}
	conv, hasConv, err := loadOptionalConversation(root, op.Handle)
	if err != nil {
		return err
	}
	if hasConv {
		matchesPrior := op.PriorConversation != nil && reflect.DeepEqual(conv, *op.PriorConversation)
		matchesPending := conv.LaunchNonce == op.SeatNonce && conv.State == CapturePending
		if !matchesPrior && !matchesPending {
			return fmt.Errorf("conversation for %s progressed beyond staged pending", op.Handle)
		}
	}
	return nil
}

func rollbackPathBIntent(req SeatReplaceRequest, tmuxBackend *TmuxBackend, journal LaunchJournal, sessionID, sessionName, oldPaneID string, r SeatReplaceResult) SeatReplaceResult {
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
		r.refuse("binding_changed", "binding changed before intent rollback")
		return r
	}
	if req.Generation != "" && req.Generation != liveBinding.EffectiveGeneration() {
		r.refuse("generation_mismatch", "preview the current generation before rolling back")
		return r
	}
	if op.Dispatched {
		r.refuse("seat_replace_unfinished", fmt.Sprintf("replacement window creation for %s was already dispatched; cannot roll back as zero-effect", op.Handle))
		return r
	}
	inv, fErr := tmuxBackend.inspectServerPanesForIntent(req.Context, op.Baseline, sessionID, sessionName, op.Handle, op.SeatNonce)
	if fErr != nil {
		r.refuse("seat_replace_unfinished", "cannot prove zero tmux effect under lease before intent rollback; rerun to inspect")
		return r
	}
	if len(inv.moved) > 0 {
		if len(inv.moved) == 1 {
			r.Target.Resource = tmuxPaneResource(inv.moved[0].pane)
		}
		r.refuse("seat_leaf_moved", fmt.Sprintf("replacement pane(s) %s for %s exist outside bound tmux session %s; intent preserved", formatMovedPanes(inv.moved), op.Handle, sessionName))
		return r
	}
	if inv.found || len(inv.unmarked) > 0 || len(inv.unexpected) > 0 {
		r.refuse("seat_replace_unfinished", "cannot prove zero tmux effect under lease before intent rollback; rerun to inspect")
		return r
	}
	if moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(req.Context, op.Baseline, oldPaneID); absErr != nil || moved {
		r.refuse("seat_replace_unfinished", fmt.Sprintf("old pane %s is not confirmed globally absent", oldPaneID))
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
	r.refuse("seat_op_aborted_clean", "previous seat replace attempt created no replacement window and snapshots were restored cleanly; rerun "+req.command())
	return r
}

func promoteDiscoveredPathBJournal(req SeatReplaceRequest, journal LaunchJournal, newPaneID string, r *SeatReplaceResult) (LaunchJournal, bool) {
	op := journal.SeatOp
	lease, err := acquireLeaseWithPreflight(req.Root, op.SeatNonce, req.Preflight, req.admission())
	if err != nil {
		r.refuse(seatLeaseErrorReason(err), seatLeaseErrorRemedy(err))
		return LaunchJournal{}, false
	}
	defer func() { _ = lease.Release() }()
	if err := lease.LockHandles(boundHandlesSorted(op.Baseline)...); err != nil {
		r.refuse("handle_lock_unavailable", err.Error())
		return LaunchJournal{}, false
	}
	liveJournal, hasLiveJournal, jErr := loadOptionalJournal(req.Root)
	if jErr != nil || !hasLiveJournal || !reflect.DeepEqual(liveJournal, journal) {
		r.refuse("launch_journal_unresolved", "seat replacement journal changed before lock acquisition")
		return LaunchJournal{}, false
	}
	cand := buildPathBCandidateBinding(op.Baseline, op.Handle, op.TargetRevision, newPaneID)
	promoted := liveJournal
	promotedOp := *liveJournal.SeatOp
	promotedOp.Phase = SeatOpPhaseMutated
	promotedOp.NewResource = tmuxPaneResource(newPaneID)
	promotedOp.CandidateBinding = &cand
	promoted.Phase = JournalCreated
	promoted.SeatOp = &promotedOp
	if err := WriteJournal(req.Root, lease, promoted); err != nil {
		r.refuse("journal_write_failed", err.Error())
		return LaunchJournal{}, false
	}
	return promoted, true
}

// settleFailedPathBSeat settles a replacement whose pane is dead or absent. An
// empty newPaneID means that no pane of the server runs the replacement; the
// settlement then proves that again under the lease and names the old pane.
func settleFailedPathBSeat(req SeatReplaceRequest, tmuxBackend *TmuxBackend, journal LaunchJournal, newPaneID string, deadView *tmuxSeatView, ticket ExecutionTicket, hasTicket bool, disposition string, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	// Joint unprogressed admissibility check: NEVER discard progressed provider evidence.
	if !hasTicket || ticket.LaunchNonce != op.SeatNonce || !seatTicketAbandonable(ticket, op.SeatNonce) {
		reason := "seat_replace_unfinished"
		if req.AbandonFailed {
			reason = "seat_replace_progressed_evidence"
		}
		stateDesc := "missing"
		if hasTicket {
			stateDesc = string(ticket.State)
		}
		r.refuse(reason, fmt.Sprintf("replacement ticket is %s; preserving ticket, conversation, and evidence untouched for operator reconciliation", stateDesc))
		return r
	}
	conv, hasConv, convErr := loadOptionalConversation(req.Root, op.Handle)
	if convErr != nil {
		r.refuse("conversation_unreadable", convErr.Error())
		return r
	}
	if !hasConv || !replacementUnprogressed(conv, op.SeatNonce, op.KeepConversation, op.PriorConversation) {
		reason := "seat_replace_unfinished"
		if req.AbandonFailed {
			reason = "seat_replace_progressed_evidence"
		}
		r.refuse(reason, "replacement conversation is not in unprogressed pending state; preserving evidence untouched for operator reconciliation")
		return r
	}

	for _, holder := range ticket.seatProcesses() {
		if state, why := InspectHolder(holder); state != LeaseStale {
			r.refuse("seat_live_or_unverified", fmt.Sprintf("target process for %s (pid %d) is not proven exited (%s)", op.Handle, holder.PID, why))
			return r
		}
	}

	newResource, targetRes := "", op.OldResource
	if newPaneID != "" {
		newResource = tmuxPaneResource(newPaneID)
		targetRes = newResource
	}
	stopPlan, stopTargets, ok := preflightTargetVacancyOrStop(req, op.Baseline, op.Handle, targetRes, op.PriorTicket, &r)
	if !ok {
		return r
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

	// Revalidate journal, binding/generation CAS, and unprogressed ticket under lease.
	liveJournal, hasLiveJournal, jErr := loadOptionalJournal(req.Root)
	if jErr != nil || !hasLiveJournal || !reflect.DeepEqual(liveJournal, journal) {
		r.refuse("launch_journal_unresolved", "seat replacement journal changed before lock acquisition")
		return r
	}
	liveBinding, bErr := LoadBinding(req.Root)
	if bErr != nil || !reflect.DeepEqual(liveBinding, op.Baseline) {
		r.refuse("binding_changed", "launch binding changed before lock acquisition")
		return r
	}
	if req.Generation != "" && req.Generation != liveBinding.EffectiveGeneration() {
		r.refuse("generation_mismatch", "preview the current generation before settling the failed seat")
		return r
	}
	liveTicket, hasLiveTicket, tErr := loadOptionalExecutionTicket(req.Root, op.Handle)
	if tErr != nil || !hasLiveTicket || liveTicket.LaunchNonce != op.SeatNonce || !seatTicketAbandonable(liveTicket, op.SeatNonce) {
		r.refuse("seat_replace_progressed_evidence", "replacement ticket changed before lock acquisition; preserving evidence untouched")
		return r
	}
	if newPaneID == "" {
		sessionID, sessionName, err := parseTmuxSessionResource(op.Baseline)
		if err != nil {
			r.refuse("invalid_bound_resource", err.Error())
			return r
		}
		inv, err := tmuxBackend.inspectServerPanesForIntent(req.Context, op.Baseline, sessionID, sessionName, op.Handle, op.SeatNonce)
		if err != nil || inv.found || len(inv.unmarked) > 0 || len(inv.moved) > 0 || len(inv.unexpected) > 0 {
			r.refuse("seat_replace_unfinished", "cannot prove under lease that no pane runs the replacement; rerun to inspect")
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
		r.Target.WakeState = stopTargets[0].WakeState
		if wakeErr != nil {
			if wakeReason == "" {
				wakeReason = "wake_retire_failed"
			}
			r.refuse(wakeReason, wakeErr.Error())
			return r
		}
	} else {
		if _, _, ok := preflightTargetVacancyOrStop(req, op.Baseline, op.Handle, targetRes, op.PriorTicket, &r); !ok {
			return r
		}
	}

	// Persist Phase: "settling_absent" with Settlement BEFORE closing deadView or modifying any file.
	settlement := buildSeatOpSettlement(op.Baseline, op.Handle, op.TargetRevision, disposition)
	settling := liveJournal
	settlingOp := *liveJournal.SeatOp
	settlingOp.Phase = SeatOpPhaseSettlingAbsent
	settlingOp.NewResource = newResource
	settlingOp.CandidateBinding = nil
	settlingOp.Settlement = settlement
	settling.Phase = JournalIntent
	settling.SeatOp = &settlingOp
	if err := WriteJournal(req.Root, lease, settling); err != nil {
		r.refuse("journal_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_settling_journal_written"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}
	_ = deadView
	return applySettlingAbsentSteps(req, tmuxBackend, lease, settling, r)
}
