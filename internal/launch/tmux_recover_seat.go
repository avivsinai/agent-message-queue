package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// SeatRuntimeState selects the independent evidence needed from the wake
// and provider. A neighbor never needs to report a new conversation.
type SeatRuntimeState int

const (
	SeatLiveNeighbor SeatRuntimeState = iota
	SeatExited
	SeatWaiting
	SeatReplacement
)

// TmuxSeatAttempt is persisted with the replacement ticket before contacting
// tmux. The old pane marker is consumed before respawn. If dispatch stops
// between those operations the result is uncertain and cannot be retried.
type TmuxSeatAttempt struct {
	PreviousGeneration string            `json:"previous_generation"`
	Previous           TmuxSeatProcess   `json:"previous"`
	ExitedAt           string            `json:"exited_at"`
	Neighbors          map[string]string `json:"neighbors"`
	Authority          string            `json:"authority"`
}

type retainedSeat struct {
	agent  plannedAgent
	ticket ExecutionTicket
	wake   string
	view   tmuxSeatView
}

func (b *TmuxBackend) inspectSeat(r ReconcileRequest, binding BindingRecord, agent plannedAgent, pane, replacement string) (retainedSeat, error) {
	seat := retainedSeat{agent: agent}
	if agent.write || pane == "" {
		return seat, fmt.Errorf("missing bound pane or saved conversation")
	}
	t, err := LoadExecutionTicket(r.Root, agent.plan.Handle)
	if err != nil {
		return seat, err
	}
	seat.ticket = t
	project, pid, err := canonicalDirectory(r.ProjectRoot)
	if err != nil {
		return seat, err
	}
	session, sid, err := canonicalDirectory(r.Root.Base())
	if err != nil {
		return seat, err
	}
	if !t.RecoverExitedSeat || t.Handle != agent.plan.Handle || project != t.ProjectRoot || pid != t.ProjectIdentity || session != t.SessionRoot || sid != t.SessionIdentity {
		return seat, fmt.Errorf("managed exec evidence for this project and session is missing")
	}
	record, err := LoadConversation(r.Root, t.Handle)
	if err != nil || record.State != CaptureReady || !ticketNamesConversation(t, record) || record.Identity.Provider != t.Provider || record.Identity.ID != agent.plan.ConversationID || !reflect.DeepEqual(record, agent.record) {
		return seat, fmt.Errorf("saved conversation differs from the authorized resume")
	}
	v, err := b.seatView(r.Context, pane)
	if err != nil {
		return seat, err
	}
	seat.view = v
	anchor, generation := t.TmuxPane, t.LaunchNonce
	if a := t.RecoveryAttempt; a != nil && v.generation == a.PreviousGeneration {
		if !v.dead || v.deadTime != a.ExitedAt || t.TmuxPane != nil || t.State != ExecutionPending {
			return seat, fmt.Errorf("previous pane no longer proves this attempt unexecuted")
		}
		anchor, generation = &a.Previous, a.PreviousGeneration
	}
	if anchor == nil || v.pane != anchor.Pane || v.window != anchor.Window || v.session != anchor.Session || v.handle != t.Handle || v.layout != binding.LaunchNonce || v.layout != anchor.LayoutNonce || v.generation != generation || v.serverPID != anchor.Server.PID || strconv.Itoa(v.serverPID) != parseTmuxEpoch(binding) {
		return seat, fmt.Errorf("pane, generation or server differs from the recorded exec")
	}
	if state, _ := InspectHolder(anchor.Server); state != LeaseValid || CompareBootID(anchor.Server.BootID, anchor.Exec.BootID) != BootIDMatch {
		return seat, fmt.Errorf("tmux server or boot identity changed")
	}
	holderState, _ := InspectHolder(anchor.Exec)
	if v.dead {
		waitingCapture := t.Handle != replacement && t.ConversationID == "" && ticketNamesConversation(t, record)
		if t.RecoveryAttempt == nil && t.State != ExecutionAcknowledged && !waitingCapture {
			return seat, fmt.Errorf("previous exec did not acknowledge the saved session")
		}
		if t.RecoveryAttempt != nil && v.generation == t.LaunchNonce {
			return seat, fmt.Errorf("replacement exited before recovery was confirmed")
		}
		if holderState != LeaseStale {
			return seat, fmt.Errorf("recorded exec is not proven stale")
		}
	} else if holderState != LeaseValid || v.panePID != anchor.PaneProcess.PID || !ProcessRunsUnder(anchor.Exec.PID, anchor.PaneProcess) {
		return seat, fmt.Errorf("live pane does not contain its recorded managed exec")
	}
	observed := t
	observed.TmuxPane = anchor
	if r.CheckSeatRuntime == nil {
		return seat, fmt.Errorf("wake and runtime identity inspection unavailable")
	}
	state := SeatLiveNeighbor
	if v.dead {
		state = SeatExited
		if t.Handle != replacement {
			state = SeatWaiting
		}
	} else if t.RecoveryAttempt != nil || t.Handle == replacement {
		state = SeatReplacement
	}
	seat.wake, err = r.CheckSeatRuntime(observed, state)
	return seat, err
}

// Post-spawn capture writes the observed ID to the conversation record.
// A fresh capture ticket still has the empty ID sent to the provider.
func ticketNamesConversation(t ExecutionTicket, r ConversationRecord) bool {
	if t.ConversationID != "" {
		return t.ConversationID == r.Identity.ID
	}
	return t.Mode == AdapterModeCapture && !t.PreSpawnAcquire && t.State == ExecutionSpawnAttempted && t.LaunchNonce == r.LaunchNonce && t.TmuxPane != nil && t.ProviderProcess != nil && sameProcessHolder(t.TmuxPane.Exec, *t.ProviderProcess)
}

func (s retainedSeat) neighborDigest() (string, error) {
	return digestCanonical(struct {
		Pane         *TmuxSeatProcess
		Generation   string
		Conversation ConversationRecord
		Wake         string
		ExitedAt     string `json:",omitempty"`
	}{s.ticket.TmuxPane, s.ticket.LaunchNonce, s.agent.record, s.wake, s.view.deadTime})
}

// Recovery is opt-in on a present layout. A live pane needs no further
// proof to take the ordinary focus path unless dispatch is outstanding.
func (b *TmuxBackend) needsSeatRecovery(r ReconcileRequest, handle, pane string) (bool, error) {
	ctx, cancel := context.WithTimeout(r.Context, backendCommandTimeout)
	defer cancel()
	out, err := b.run(ctx, b.args("display-message", "-p", "-t", pane, tmuxFormat("pane_id", "pane_dead"))...)
	if err != nil {
		return false, seatRefusal(handle, "cannot inspect bound pane "+pane, err)
	}
	switch strings.TrimSpace(out) {
	case pane + "|1":
		return true, nil
	case pane + "|0":
	default:
		return false, seatRefusal(handle, "cannot verify bound pane "+pane, nil)
	}
	ticket, err := LoadExecutionTicket(r.Root, handle)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, seatRefusal(handle, "cannot inspect recovery attempt", err)
	}
	return ticket.RecoveryAttempt != nil, nil
}

type seatRecoveryError struct {
	handle, reason string
	detail         error
}

func (e *seatRecoveryError) Error() string { return fmt.Sprintf("seat %s: %s", e.handle, e.reason) }
func seatRefusal(handle, reason string, detail error) error {
	return &seatRecoveryError{handle, reason, detail}
}

func (b *TmuxBackend) recoverExitedSeat(r ReconcileRequest, lease *Lease, agents []plannedAgent, binding BindingRecord, result *ReconcileResult) (bool, error) {
	byHandle := make(map[string]string)
	needsRecovery := make(map[string]bool)
	var firstTarget string
	for _, resource := range binding.Resources.Resources {
		pane, ok := parseTmuxPaneResource(resource.OpaqueID)
		h := resource.Agent
		if !ok || h == "" {
			continue
		}
		if byHandle[h] != "" {
			return true, seatRefusal(h, "multiple bound panes", nil)
		}
		byHandle[h] = pane
		needs, err := b.needsSeatRecovery(r, h, pane)
		if err != nil {
			return true, err
		}
		if needs {
			needsRecovery[h] = true
			if firstTarget == "" {
				firstTarget = h
			}
		}
	}
	if firstTarget == "" {
		return false, nil
	}
	if r.HeldLease != nil {
		return true, seatRefusal(firstTarget, "explicit launch with its own lease required", nil)
	}
	if len(byHandle) != len(agents) || len(agents) != len(r.Config.Agents) {
		return true, seatRefusal(firstTarget, "bound seats differ from the complete resume plan", nil)
	}
	var targets []string
	for _, cfg := range r.Config.Agents {
		if byHandle[cfg.Handle] == "" {
			return true, seatRefusal(cfg.Handle, "no bound pane in the layout", nil)
		}
		if needsRecovery[cfg.Handle] {
			targets = append(targets, cfg.Handle)
		}
	}
	for _, a := range agents {
		row := &result.Agents[a.index]
		row.ConversationDisposition = DispositionUnchanged
		row.Reason = ""
		if needsRecovery[a.plan.Handle] {
			row.ConversationDisposition = DispositionNotAttempted
		}
	}
	var err error
	for i, handle := range targets {
		if i == 0 {
			err = b.recoverBoundSeat(r, lease, agents, byHandle, binding, handle, result)
		} else {
			err = b.recoverNextSeat(r, agents, byHandle, binding, handle, result)
		}
		if err != nil {
			return true, err
		}
	}
	result.Backend, result.Outcome = LauncherTMux, OutcomeRecovered
	return true, nil
}

func (b *TmuxBackend) recoverNextSeat(r ReconcileRequest, agents []plannedAgent, panes map[string]string, binding BindingRecord, handle string, result *ReconcileResult) (err error) {
	nonce, err := generateNonce()
	if err != nil {
		return seatRefusal(handle, "cannot allocate recovery generation", err)
	}
	lease, err := AcquireLease(r.Root, nonce)
	if err != nil {
		return seatRefusal(handle, "launch lease unavailable", err)
	}
	defer func() { err = errors.Join(err, lease.Release()) }()
	handles := make([]string, 0, len(agents))
	for _, agent := range agents {
		handles = append(handles, agent.plan.Handle)
	}
	if err = lease.LockHandles(handles...); err != nil {
		return seatRefusal(handle, "cannot lock fleet for next recovery", err)
	}
	current, err := LoadBinding(r.Root)
	if err != nil || !reflect.DeepEqual(current, binding) {
		return seatRefusal(handle, "layout binding changed between recoveries", err)
	}
	inspection, err := b.Inspect(InspectRequest{Binding: binding, Root: r.Root})
	if err != nil {
		return seatRefusal(handle, "cannot inspect layout between recoveries", err)
	}
	if inspection.Status != InspectPresent {
		return seatRefusal(handle, "layout changed between recoveries", errors.New(inspection.Evidence))
	}
	return b.recoverBoundSeat(r, lease, agents, panes, binding, handle, result)
}

func (b *TmuxBackend) recoverBoundSeat(r ReconcileRequest, lease *Lease, agents []plannedAgent, panes map[string]string, binding BindingRecord, handle string, result *ReconcileResult) error {
	seats := make([]retainedSeat, 0, len(agents))
	var target retainedSeat
	for _, a := range agents {
		seat, err := b.inspectSeat(r, binding, a, panes[a.plan.Handle], handle)
		if err != nil {
			return seatRefusal(a.plan.Handle, err.Error(), nil)
		}
		if a.plan.Handle == handle {
			target = seat
		} else if seat.ticket.RecoveryAttempt != nil {
			return seatRefusal(a.plan.Handle, "another recovery is outstanding", nil)
		}
		seats = append(seats, seat)
	}
	if target.ticket.Handle == "" {
		return seatRefusal(handle, "missing recovery target", nil)
	}
	if !target.view.dead && target.ticket.RecoveryAttempt == nil {
		return seatRefusal(handle, "pane changed before recovery; launch again", nil)
	}
	target.agent.plan.LaunchNonce = lease.LaunchNonce()
	if err := b.recoverSeat(r, lease, seats, binding, target, result.SemanticDigest); err != nil {
		var refusal *seatRecoveryError
		if errors.As(err, &refusal) {
			return err
		}
		return seatRefusal(handle, err.Error(), nil)
	}
	row := &result.Agents[target.agent.index]
	row.RecoveredPane, row.ResumedID, row.ConversationDisposition, row.Reason = target.view.pane, target.ticket.ConversationID, DispositionResumed, "recovered"
	return nil
}

func recordSeatRefusal(result *ReconcileResult, err error) {
	result.Backend, result.Outcome, result.AggregateCode, result.Reason = LauncherTMux, OutcomeActionRequired, 6, err.Error()
	var refusal *seatRecoveryError
	errors.As(err, &refusal)
	for i := range result.Agents {
		row := &result.Agents[i]
		if row.ConversationDisposition == DispositionResumed && row.RecoveredPane == "" {
			row.ConversationDisposition = DispositionNotAttempted
		}
		if refusal != nil && row.Handle == refusal.handle {
			row.Code, row.Reason = 6, refusal.reason
			if row.RecoveredPane == "" {
				row.ConversationDisposition = DispositionActionRequired
			}
			if refusal.detail != nil {
				row.DebugDetail = refusal.detail.Error()
			}
		}
	}
}

func (b *TmuxBackend) recoverSeat(r ReconcileRequest, lease *Lease, seats []retainedSeat, binding BindingRecord, s retainedSeat, authority string) error {
	t, v := s.ticket, s.view
	plan := s.agent.plan
	neighbors := make(map[string]string, len(seats)-1)
	for _, neighbor := range seats {
		if neighbor.ticket.Handle == t.Handle {
			continue
		}
		digest, err := neighbor.neighborDigest()
		if err != nil {
			return err
		}
		neighbors[neighbor.ticket.Handle] = digest
	}
	if a := t.RecoveryAttempt; a != nil {
		for handle, digest := range neighbors {
			if a.Neighbors[handle] != digest {
				return fmt.Errorf("seat %s changed since recovery was recorded", handle)
			}
		}
		if len(a.Neighbors) != len(neighbors) {
			return fmt.Errorf("neighbor roster changed since recovery was recorded")
		}
		if a.Authority != authority {
			return fmt.Errorf("outstanding attempt differs from the authorized resume")
		}
		// Replay only the existing ticket. The new reconcile lease owns the
		// handle, but the wrapper must present the recorded dispatch nonce.
		plan.LaunchNonce = t.LaunchNonce
	}
	if v.dead {
		if t.RecoveryAttempt == nil {
			attempt := &TmuxSeatAttempt{PreviousGeneration: t.LaunchNonce, Previous: *t.TmuxPane, ExitedAt: v.deadTime, Authority: authority, Neighbors: neighbors}
			if err := writeTicketsForAttempt(r, lease, []plannedAgent{s.agent}, r.AMQPath, LauncherTMux, binding.Profile, attempt); err != nil {
				return err
			}
		}
		cmd := agentCommand(CreateRequest{AMQPath: r.AMQPath, Root: r.Root}, plan)
		if err := b.respawnRetained(r.Context, v, plan.LaunchNonce, cmd); err != nil {
			return err
		}
	}
	if err := lease.Release(); err != nil {
		return err
	}
	// The wrapper acquires the launch lease to publish its new holder.
	ctx, cancel := context.WithTimeout(r.Context, backendHealthTimeout)
	defer cancel()
	waitRequest := r
	waitRequest.Context = ctx
	for {
		live, err := b.inspectSeat(waitRequest, binding, s.agent, v.pane, t.Handle)
		if err == nil && !live.view.dead && live.ticket.LaunchNonce == plan.LaunchNonce {
			break
		}
		if sleepContext(ctx, backendHealthPoll) != nil {
			return fmt.Errorf("replacement is unconfirmed: %v", err)
		}
	}
	finish, err := acquireExecutionLease(r.Root, plan.LaunchNonce)
	if err != nil {
		return err
	}
	return b.finishSeat(r, finish, binding, seats, s)
}

func (b *TmuxBackend) finishSeat(r ReconcileRequest, lease *Lease, binding BindingRecord, seats []retainedSeat, s retainedSeat) (err error) {
	defer func() { err = errors.Join(err, lease.Release()) }()
	handles := make([]string, 0, len(seats))
	for _, before := range seats {
		handles = append(handles, before.ticket.Handle)
	}
	if err = lease.LockHandles(handles...); err != nil {
		return err
	}
	current, err := LoadBinding(r.Root)
	if err != nil || !reflect.DeepEqual(current, binding) {
		return fmt.Errorf("layout binding changed before confirmation")
	}
	var completed ExecutionTicket
	for _, before := range seats {
		after, err := b.inspectSeat(r, binding, before.agent, before.view.pane, s.ticket.Handle)
		if err != nil {
			return fmt.Errorf("seat %s: %w", before.ticket.Handle, err)
		}
		if before.ticket.Handle == s.ticket.Handle && after.view.dead {
			return fmt.Errorf("seat %s exited during confirmation", after.ticket.Handle)
		}
		if before.ticket.Handle == s.ticket.Handle {
			completed = after.ticket
			continue
		}
		if after.ticket.RecoveryAttempt != nil || after.view.dead != before.view.dead || after.view.deadTime != before.view.deadTime ||
			after.ticket.LaunchNonce != before.ticket.LaunchNonce || !reflect.DeepEqual(after.ticket.TmuxPane, before.ticket.TmuxPane) || after.wake != before.wake {
			return fmt.Errorf("seat %s changed during recovery", before.ticket.Handle)
		}
	}
	if completed.LaunchNonce != lease.LaunchNonce() || completed.State != ExecutionAcknowledged {
		return fmt.Errorf("replacement generation is unconfirmed")
	}
	if completed.RecoveryAttempt == nil {
		return nil
	}
	completed.RecoveryAttempt = nil
	return writeExecutionTicket(r.Root, lease, completed, false)
}

// The tmux server evaluates the complete guard against the selected pane.
// Consuming the generation first fences another client replaying this command.
func (b *TmuxBackend) respawnRetained(ctx context.Context, v tmuxSeatView, nonce, cmd string) error {
	if !validUUID(v.generation) || !validUUID(v.layout) || !validUUID(nonce) || fsq.ValidateHandle(v.handle) != nil || !tmuxPaneID(v.pane) {
		return fmt.Errorf("invalid recovery identity")
	}
	guard := "#{&&:#{pane_dead},#{==:#{pane_start_command},#{" + tmuxSeatCommandOption + "}}}"
	for _, pair := range [][2]string{{"pid", strconv.Itoa(v.serverPID)}, {"start_time", v.epoch}, {"session_id", v.session}, {"window_id", v.window}, {"pane_id", v.pane}, {"pane_dead_time", v.deadTime}, {"remain-on-exit", "on"}, {tmuxPaneNonceOption, v.layout}, {tmuxSeatGenerationOption, v.generation}, {"@amq_pane_agent", v.handle}} {
		guard = "#{&&:" + guard + ",#{==:#{" + pair[0] + "}," + pair[1] + "}}"
	}
	branch := "set-option -p -t " + v.pane + " " + tmuxSeatGenerationOption + " " + nonce + " ; respawn-pane -t " + v.pane + " " + shellQuote(cmd) + " ; set-option -pF -t " + v.pane + " " + tmuxSeatCommandOption + " '#{pane_start_command}' ; display-message -p dispatched"
	ctx, cancel := context.WithTimeout(ctx, backendCommandTimeout)
	defer cancel()
	out, err := b.run(ctx, b.args("if-shell", "-F", "-t", v.pane, guard, branch, "display-message -p refused")...)
	if err != nil {
		return seatRefusal(v.handle, "tmux did not confirm dispatch to pane "+v.pane, err)
	}
	if strings.TrimSpace(out) != "dispatched" {
		return fmt.Errorf("pane identity changed before respawn")
	}
	return nil
}
