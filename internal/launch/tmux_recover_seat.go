package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
)

func embeddedCodexExecutionProven(ticket ExecutionTicket) bool {
	if ticket.Provider != CodexProvider || ticket.Mode != AdapterModeCapture || ticket.PreSpawnAcquire || ticket.Wrapper != nil ||
		ticket.LaunchNonce == "" || ticket.ProviderProcess == nil || ticket.State != ExecutionSpawnAttempted && ticket.State != ExecutionAcknowledged {
		return false
	}
	holder := ticket.SeatExecHolder()
	if holder == nil {
		return ticket.Backend == LauncherTMux && !ticket.RecoverExitedSeat && ticket.TmuxPane == nil
	}
	return sameProcessHolder(*holder, *ticket.ProviderProcess)
}

// Embedded Codex has no wrapper to acknowledge after its provider exec. Its
// matching holders identify its provider process, which must have left AMQ.
func executionProviderReady(ticket ExecutionTicket) bool {
	return ticket.State == ExecutionAcknowledged || embeddedCodexExecutionProven(ticket) && captureProviderExecConfirmed(ticket)
}

// executionProviderExitedProven uses durable spawn evidence only after the
// caller proves the provider terminal is dead or absent. Failed exec returns
// the ticket to pending/spawn_failed without a provider process.
func executionProviderExitedProven(ticket ExecutionTicket) bool {
	return ticket.State == ExecutionAcknowledged || embeddedCodexExecutionProven(ticket)
}

// executionProviderReadyForState requires a provider image only while the
// replacement terminal is live.
func executionProviderReadyForState(ticket ExecutionTicket, exited bool) bool {
	if exited {
		return executionProviderExitedProven(ticket)
	}
	return executionProviderReady(ticket)
}

// SeatRuntimeState selects the independent evidence needed from the wake
// and provider. A neighbor never needs to report a new conversation.
type SeatRuntimeState int

// ResumeProven reports whether a running provider confirms which saved
// conversation it resumed. Seat recovery replaces a seat only with that proof.
// Codex uses rollout and writer-lock proof through ResumeProofSupported.
// agy has no exited-seat conversation proof.
func ResumeProven(provider string) bool {
	return provider == ClaudeProvider || provider == PiProvider
}

// ErrResumeProofUnavailable marks a failed provider-specific resume proof.
var ErrResumeProofUnavailable = errors.New("resume proof unavailable")

// ResumeProofSupported admits a ticket to backend-specific runtime proof.
// Embedded Codex uses rollout and lock proof; daemon capture remains refused.
// The Codex replacement proof needs the previous seat generation, which only
// the tmux backend records in RecoveryAttempt, so Codex resume is supported on
// tmux alone; Rex and Ghostty refuse it with a typed reason before any pane
// changes.
func ResumeProofSupported(ticket ExecutionTicket) bool {
	if ResumeProven(ticket.Provider) {
		return true
	}
	if ticket.Backend != LauncherTMux {
		return false
	}
	// A launch that stopped after writing the attempt ticket but before
	// respawn-pane leaves a pending ticket with no provider process. An
	// ordinary (not FreshReplace) RecoveryAttempt is itself the evidence: it
	// is written only after the previous execution passed the proof, and
	// inspectSeat already matched the dead pane to attempt.Previous. Accept it
	// so the retry resumes instead of refusing. Production never writes
	// PriorTicket on these attempts (ExecutionTicket.Validate rejects it).
	if ticket.Provider == CodexProvider && ticket.ProviderProcess == nil && ticket.RecoveryAttempt != nil && !ticket.RecoveryAttempt.FreshReplace &&
		ticket.Mode == AdapterModeCapture && ticket.Wrapper == nil && !ticket.PreSpawnAcquire {
		return true
	}
	return embeddedCodexExecutionProven(ticket)
}

func seatReplaceRecoveryRemedy(session, handle string) string {
	return seatReplaceCommand(session, handle, false)
}

// seatReplaceCommand names the replacement of a seat. A rerun must repeat the
// --keep-conversation of the stored replacement, or it refuses.
func seatReplaceCommand(session, handle string, keep bool) string {
	command := []string{"amq", "launch", "seat", "replace", "--session", session, "--handle", handle}
	if keep {
		command = append(command, "--keep-conversation")
	}
	return commandLine("", nil, command)
}

func seatReplaceRecoveryRemedies(session string, handles []string) string {
	remedies := make([]string, 0, len(handles))
	for _, handle := range handles {
		remedies = append(remedies, seatReplaceRecoveryRemedy(session, handle))
	}
	return strings.Join(remedies, "; ")
}

func refuseUnprovenSeatRecovery(ticket ExecutionTicket, session string) error {
	if ResumeProofSupported(ticket) {
		return nil
	}
	detail := fmt.Sprintf("runtime conversation evidence unavailable for %s", ticket.Provider)
	if ticket.RecoveryAttempt != nil {
		return errors.New(detail)
	}
	return fmt.Errorf("%s; start fresh with %s", detail, seatReplaceRecoveryRemedy(session, ticket.Handle))
}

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
	PreviousGeneration string                       `json:"previous_generation"`
	Previous           TmuxSeatProcess              `json:"previous"`
	ExitedAt           string                       `json:"exited_at"`
	Neighbors          map[string]string            `json:"neighbors,omitzero"` // digests from earlier tickets
	NeighborSeats      map[string]tmuxNeighborState `json:"neighbor_seats,omitzero"`
	Authority          string                       `json:"authority"`
	FreshReplace       bool                         `json:"fresh_replace,omitempty"`
	KeepConversation   bool                         `json:"keep_conversation,omitempty"`
	BaselineBinding    *BindingRecord               `json:"baseline_binding,omitempty"`
	TargetRevision     string                       `json:"target_revision,omitempty"`
	PriorTicket        *ExecutionTicket             `json:"prior_ticket,omitempty"`
	PriorConversation  *ConversationRecord          `json:"prior_conversation,omitempty"`
}

// Render the operator's command against the inspected server, even if it
// will be pasted in a shell with a different TMUX or TMUX_TMPDIR.
func unconfirmedSeatRemedy(binding BindingRecord, session string) string {
	server := "tmux -S " + tmuxRemedyArg(strings.TrimPrefix(binding.InstanceIdentity, "tmux-socket:"))
	var retire []string
	if _, name, err := parseTmuxSessionResource(binding); err == nil {
		retire = append(retire, server+" kill-session -t "+tmuxRemedyArg("="+name))
	} else if window, ok := parseTmuxWindowOwned(binding); ok && tmuxObjectID(window, '@') {
		retire = append(retire, server+" kill-window -t "+window)
	} else {
		// A current-window placement owns only the participant panes.
		for _, pane := range tmuxOwnedPaneIDs(binding) {
			if pane != binding.Placement.Effective.LauncherPane {
				retire = append(retire, server+" kill-pane -t "+pane)
			}
		}
	}
	relaunch := "amq launch --session " + shellQuote(session)
	return "retry " + relaunch + " after the replacement identifies itself, or let the current turns end and run " +
		strings.Join(retire, " && ") + "; this ends the live seats of that layout too; their saved conversations resume on the next " + relaunch
}

// Shell quotes preserve ordinary paths. Octal quoting also keeps control
// bytes out of the printed terminal line while preserving the argument.
func tmuxRemedyArg(value string) string {
	if strings.IndexFunc(value, func(r rune) bool { return !unicode.IsPrint(r) }) < 0 {
		return shellQuote(value)
	}
	var arg strings.Builder
	arg.WriteString("$'")
	for i := 0; i < len(value); i++ {
		fmt.Fprintf(&arg, "\\%03o", value[i])
	}
	arg.WriteByte('\'')
	return arg.String()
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
	if a := t.RecoveryAttempt; a != nil && a.FreshReplace {
		return seat, errors.New(unresolvedReplaceRemedy(r.Root, r.Session, t.Handle))
	}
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
		// The seat is dead, so durable spawn evidence suffices: an embedded
		// Codex that stays spawn_attempted is proven by its recorded provider
		// process, without requiring a live image that has left AMQ.
		if t.RecoveryAttempt == nil && !executionProviderReadyForState(t, v.dead) && !waitingCapture {
			return seat, fmt.Errorf("previous exec did not acknowledge the saved session")
		}
		if t.RecoveryAttempt != nil && v.generation == t.LaunchNonce && !executionProviderReadyForState(t, v.dead) {
			return seat, fmt.Errorf("replacement exited without acknowledging its conversation")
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
	if state == SeatExited {
		if err := refuseUnprovenSeatRecovery(observed, r.Session); err != nil {
			return seat, err
		}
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
	// Embedded Codex stays spawn_attempted; daemon Codex is PreSpawnAcquire,
	// which the next line rejects, so only spawn_attempted reaches the check.
	captureState := t.State == ExecutionSpawnAttempted
	if t.Mode != AdapterModeCapture || t.PreSpawnAcquire || !captureState ||
		t.LaunchNonce != r.LaunchNonce || t.ProviderProcess == nil {
		return false
	}
	// Older tickets can omit Backend; their populated backend anchor is the
	// same evidence the previous tmux-only matcher used.
	if (t.Backend == "" || t.Backend == LauncherTMux) && t.TmuxPane != nil {
		return sameProcessHolder(t.TmuxPane.Exec, *t.ProviderProcess)
	}
	if t.Provider != CodexProvider {
		return false
	}
	if (t.Backend == "" || t.Backend == LauncherRex) && t.RexSeat != nil && t.RexSeat.Holder != nil {
		return sameProcessHolder(*t.RexSeat.Holder, *t.ProviderProcess)
	}
	if (t.Backend == "" || t.Backend == LauncherGhostty) && t.GhosttySeat != nil && t.GhosttySeat.Holder != nil {
		return sameProcessHolder(*t.GhosttySeat.Holder, *t.ProviderProcess)
	}
	return false
}

// TmuxRecoveryIssue records why confirmation ended with an operator-visible refusal.
type TmuxRecoveryIssue struct {
	PreviousGeneration string `json:"previous_generation"`
	Detail             string `json:"detail"`
}

// Keep each comparison fact so a changed neighbor can be named precisely.
type tmuxNeighborState struct {
	Anchor       TmuxSeatProcess `json:"anchor"`
	Generation   string          `json:"generation"`
	Conversation string          `json:"conversation"`
	Wake         string          `json:"wake"`
	ExitedAt     string          `json:"exited_at,omitempty"`
}

func (s retainedSeat) anchor() *TmuxSeatProcess {
	if a := s.ticket.RecoveryAttempt; a != nil && s.view.generation == a.PreviousGeneration {
		return &a.Previous
	}
	return s.ticket.TmuxPane
}

func (s retainedSeat) neighborState() (tmuxNeighborState, error) {
	digest, err := digestCanonical(s.agent.record)
	if err != nil {
		return tmuxNeighborState{}, err
	}
	return tmuxNeighborState{*s.anchor(), s.view.generation, digest, s.wake, s.view.deadTime}, nil
}

func (a *TmuxSeatAttempt) validateNeighbors(target string) error {
	soleSeatFresh := a.FreshReplace && a.BaselineBinding != nil && boundAgentCount(a.BaselineBinding.Resources.Resources) == 1
	if (a.Neighbors == nil) == (a.NeighborSeats == nil) {
		if !soleSeatFresh || a.Neighbors != nil || a.NeighborSeats != nil {
			return errors.New("tmux recovery attempt requires one neighbor snapshot")
		}
	}
	for h, d := range a.Neighbors {
		if h == target || fsq.ValidateHandle(h) != nil || !validDigest(d) {
			return errors.New("invalid digest in tmux neighbor snapshot")
		}
	}
	for h, s := range a.NeighborSeats {
		if h == target || fsq.ValidateHandle(h) != nil || !validUUID(s.Generation) || !validDigest(s.Conversation) || s.Anchor.validate() != nil {
			return errors.New("invalid seat in tmux neighbor snapshot")
		}
		if s.ExitedAt != "" {
			if _, err := strconv.ParseUint(s.ExitedAt, 10, 64); err != nil {
				return errors.New("invalid neighbor exit time")
			}
		}
	}
	return nil
}

func (a *TmuxSeatAttempt) neighborDifference(seat retainedSeat) (string, error) {
	handle := seat.ticket.Handle
	if a.Neighbors != nil {
		// Earlier tickets kept just one digest for all four identity facts.
		digest, err := digestCanonical(struct {
			Pane         *TmuxSeatProcess
			Generation   string
			Conversation ConversationRecord
			Wake         string
			ExitedAt     string `json:",omitempty"`
		}{seat.anchor(), seat.view.generation, seat.agent.record, seat.wake, seat.view.deadTime})
		if err != nil {
			return "", err
		}
		if digest != a.Neighbors[handle] {
			return "managed seat differs from the recorded digest", nil
		}
		return "", nil
	}
	old, ok := a.NeighborSeats[handle]
	if !ok {
		return "seat was absent from the recorded layout", nil
	}
	now, err := seat.neighborState()
	if err != nil {
		return "", err
	}
	switch {
	case old.ExitedAt != now.ExitedAt && now.ExitedAt != "":
		return fmt.Sprintf("pane %s exited at %s", seat.view.pane, now.ExitedAt), nil
	case old.ExitedAt != now.ExitedAt:
		return "previously dead pane is live", nil
	case old.Generation != now.Generation:
		return "launch generation changed", nil
	case old.Anchor != now.Anchor:
		return "pane or managed process identity changed", nil
	case old.Conversation != now.Conversation:
		return "saved conversation changed", nil
	case old.Wake != now.Wake:
		return "wake identity changed", nil
	default:
		return "", nil
	}
}

// Recovery is opt-in on a present layout. A live pane needs no further
// proof to take the ordinary focus path unless dispatch is outstanding.
type seatRecoveryState struct {
	dead, dispatched bool
}

func (s seatRecoveryState) target() bool { return s.dead || s.dispatched }

func (b *TmuxBackend) seatRecoveryState(r ReconcileRequest, handle, pane string) (seatRecoveryState, error) {
	var state seatRecoveryState
	t, err := LoadExecutionTicket(r.Root, handle)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return state, seatRefusal(handle, "cannot inspect recovery attempt", err)
	}
	// A recorded dispatch is a target even if tmux cannot inspect its pane.
	state.dispatched = t.RecoveryAttempt != nil
	ctx, cancel := context.WithTimeout(r.Context, backendCommandTimeout)
	defer cancel()
	out, err := b.run(ctx, b.args("display-message", "-p", "-t", pane, tmuxFormat("pane_id", "pane_dead", tmuxSeatGenerationOption))...)
	if err != nil {
		return state, seatRefusal(handle, "cannot inspect bound pane "+pane, err)
	}
	f := strings.Split(strings.TrimSpace(out), "|")
	if len(f) != 3 || f[0] != pane || (f[1] != "0" && f[1] != "1") {
		return state, seatRefusal(handle, "cannot verify bound pane "+pane, nil)
	}
	state.dead = f[1] == "1"
	if state.dead && t.RecoveryAttempt != nil && f[2] == t.RecoveryAttempt.PreviousGeneration {
		state.dispatched = false
	}
	return state, nil
}

// An unknown layout keeps its ordinary refusal unless a pane or a ticket
// positively identifies a recovery target.
func (b *TmuxBackend) hasRecoveryTarget(r ReconcileRequest, binding BindingRecord) bool {
	for pane, h := range tmuxPersistedPaneHandles(binding) {
		state, _ := b.seatRecoveryState(r, h, pane)
		if state.target() {
			return true
		}
	}
	return false
}

func (b *TmuxBackend) recoverExitedSeat(r ReconcileRequest, lease *Lease, agents []plannedAgent, binding BindingRecord, result *ReconcileResult) (bool, error) {
	byHandle := make(map[string]string)
	needsRecovery := make(map[string]seatRecoveryState)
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
		state, err := b.seatRecoveryState(r, h, pane)
		if err != nil {
			return true, err
		}
		if state.target() {
			needsRecovery[h] = state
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
		if handles := staleConversationHandles(result.Agents); len(handles) > 0 {
			result.Remedy = seatReplaceRecoveryRemedies(r.Session, handles)
		}
		return true, seatRefusal(firstTarget, "bound seats differ from the complete resume plan", nil)
	}
	var dispatched, waiting []string
	for _, cfg := range r.Config.Agents {
		if byHandle[cfg.Handle] == "" {
			return true, seatRefusal(cfg.Handle, "no bound pane in the layout", nil)
		}
		state := needsRecovery[cfg.Handle]
		if state.dispatched {
			dispatched = append(dispatched, cfg.Handle)
		} else if state.dead {
			waiting = append(waiting, cfg.Handle)
		}
	}
	for _, a := range agents {
		row := &result.Agents[a.index]
		row.ConversationDisposition = DispositionUnchanged
		row.Reason = ""
		if needsRecovery[a.plan.Handle].target() {
			row.ConversationDisposition = DispositionNotAttempted
		}
	}
	var err error
	// Finish already dispatched work before starting dead seats in declaration order.
	for i, handle := range append(dispatched, waiting...) {
		if i == 0 {
			err = b.recoverBoundSeat(r, lease, agents, byHandle, binding, handle, result)
		} else {
			err = b.recoverNextSeat(r, agents, byHandle, binding, handle, result)
		}
		if err != nil {
			for j := range result.Agents {
				row := &result.Agents[j]
				if row.Handle != handle && row.ConversationDisposition == DispositionNotAttempted && needsRecovery[row.Handle].dead {
					row.Reason = fmt.Sprintf("dead; waits for %s to be recovered first", handle)
				}
			}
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
	lease, err := acquireLeaseWithPreflight(r.Root, nonce, r.Preflight, r.admission())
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

func codexRecoveryUsesAnotherHome(err error) bool {
	var mismatch *harnessidentity.CodexHomeMismatchError
	return errors.As(err, &mismatch)
}

func (b *TmuxBackend) recoverBoundSeat(r ReconcileRequest, lease *Lease, agents []plannedAgent, panes map[string]string, binding BindingRecord, handle string, result *ReconcileResult) error {
	var target retainedSeat
	for _, a := range agents {
		if a.plan.Handle != handle {
			continue
		}
		seat, err := b.inspectSeat(r, binding, a, panes[handle], handle)
		if err != nil {
			if seat.ticket.Handle != "" && seat.ticket.RecoveryAttempt == nil &&
				(errors.Is(err, ErrResumeProofUnavailable) && !codexRecoveryUsesAnotherHome(err) || !ResumeProofSupported(seat.ticket)) {
				result.Remedy = seatReplaceRecoveryRemedy(r.Session, seat.ticket.Handle)
			}
			if seat.ticket.RecoveryAttempt != nil {
				return seatRefusal(handle, err.Error()+"; "+unconfirmedSeatRemedy(binding, r.Session), nil)
			}
			return seatRefusal(handle, err.Error(), nil)
		}
		target = seat
		break
	}
	if target.ticket.Handle == "" {
		return seatRefusal(handle, "missing recovery target", nil)
	}
	if err := refuseUnprovenSeatRecovery(target.ticket, r.Session); err != nil {
		if target.ticket.RecoveryAttempt != nil {
			return seatRefusal(handle, err.Error()+"; "+unconfirmedSeatRemedy(binding, r.Session), nil)
		}
		result.Remedy = seatReplaceRecoveryRemedy(r.Session, handle)
		return seatRefusal(handle, err.Error(), nil)
	}
	if !target.view.dead && target.ticket.RecoveryAttempt == nil {
		return seatRefusal(handle, "pane changed before recovery; launch again", nil)
	}
	target.agent.plan.LaunchNonce = lease.LaunchNonce()
	if err := b.recoverSeat(r, lease, agents, panes, binding, target, result.SemanticDigest); err != nil {
		var refusal *seatRecoveryError
		if errors.As(err, &refusal) {
			return err
		}
		if errors.Is(err, ErrResumeProofUnavailable) && !codexRecoveryUsesAnotherHome(err) {
			result.Remedy = seatReplaceRecoveryRemedy(r.Session, handle)
		}
		return seatRefusal(handle, err.Error(), nil)
	}
	row := &result.Agents[target.agent.index]
	row.RecoveredPane, row.ResumedID, row.ConversationDisposition, row.Reason = target.view.pane, target.agent.record.Identity.ID, DispositionResumed, "recovered"
	return nil
}

func recordSeatRefusal(result *ReconcileResult, err error) {
	result.Backend, result.Outcome, result.AggregateCode, result.Reason = LauncherTMux, OutcomeActionRequired, 6, err.Error()
	refusal, _ := errors.AsType[*seatRecoveryError](err)
	markSeatRefusalRows(result, refusal)
}

func (b *TmuxBackend) recoverSeat(r ReconcileRequest, lease *Lease, agents []plannedAgent, panes map[string]string, binding BindingRecord, s retainedSeat, authority string) error {
	t, v := s.ticket, s.view
	plan := s.agent.plan
	dispatched := t.RecoveryAttempt != nil && v.generation == t.LaunchNonce
	if !dispatched {
		neighbors := make(map[string]tmuxNeighborState, len(agents)-1)
		for _, a := range agents {
			h := a.plan.Handle
			if h == t.Handle {
				continue
			}
			neighbor, err := b.inspectSeat(r, binding, a, panes[h], t.Handle)
			if err != nil {
				return seatRefusal(h, err.Error(), nil)
			}
			if prior := neighbor.ticket.RecoveryAttempt; prior != nil && (!neighbor.view.dead || neighbor.view.generation != prior.PreviousGeneration) {
				return seatRefusal(h, "another dispatch is outstanding; run amq launch again", nil)
			}
			snapshot, err := neighbor.neighborState()
			if err != nil {
				return err
			}
			neighbors[h] = snapshot
		}
		// A still-dead previous generation at the identical exit time proves the
		// prior command unexecuted. Recheck the fleet and replace the old attempt.
		anchor := s.anchor()
		attempt := &TmuxSeatAttempt{PreviousGeneration: v.generation, Previous: *anchor, ExitedAt: v.deadTime, Authority: authority, NeighborSeats: neighbors}
		if r.CheckReplacementExecutable != nil {
			if err := r.CheckReplacementExecutable(t.Provider, t.Handle, plan.Argv); err != nil {
				return fmt.Errorf("%w: %s", ErrResumeProofUnavailable, err.Error())
			}
		}
		if err := writeTicketsForAttempt(r, lease, []plannedAgent{s.agent}, r.AMQPath, LauncherTMux, binding.Profile, attempt); err != nil {
			return err
		}
		cmd := agentCommand(CreateRequest{AMQPath: r.AMQPath, Root: r.Root}, plan)
		if err := b.respawnRetained(r.Context, v, plan.LaunchNonce, cmd); err != nil {
			return err
		}
	} else {
		plan.LaunchNonce = t.LaunchNonce
		if t.RecoveryAttempt.Authority != authority {
			return errors.New("outstanding dispatch differs from the authorized resume; restore its declaration and run amq launch")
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
		if err == nil && live.ticket.TmuxPane != nil && executionProviderReadyForState(live.ticket, live.view.dead) && live.view.generation == plan.LaunchNonce {
			break
		}
		if sleepContext(ctx, backendHealthPoll) != nil {
			if err != nil {
				return fmt.Errorf("replacement is unconfirmed: %w; %s", err, unconfirmedSeatRemedy(binding, r.Session))
			}
			return errors.New("replacement is unconfirmed; " + unconfirmedSeatRemedy(binding, r.Session))
		}
	}
	finish, err := acquireExecutionLease(r.Root, plan.LaunchNonce)
	if err != nil {
		return err
	}
	return b.finishSeat(r, finish, binding, agents, panes, s)
}

func (b *TmuxBackend) finishSeat(r ReconcileRequest, lease *Lease, binding BindingRecord, agents []plannedAgent, panes map[string]string, s retainedSeat) (err error) {
	defer func() { err = errors.Join(err, lease.Release()) }()
	handles := make([]string, 0, len(agents))
	for _, a := range agents {
		handles = append(handles, a.plan.Handle)
	}
	if err := lease.LockHandles(handles...); err != nil {
		return err
	}
	current, err := LoadBinding(r.Root)
	if err != nil || !reflect.DeepEqual(current, binding) {
		return errors.New("layout binding changed before confirmation")
	}
	self, err := b.inspectSeat(r, binding, s.agent, s.view.pane, s.ticket.Handle)
	if err != nil {
		return err
	}
	completed := self.ticket
	if self.view.generation != lease.LaunchNonce() || !executionProviderReadyForState(completed, self.view.dead) {
		return errors.New("replacement generation is unconfirmed")
	}
	attempt := completed.RecoveryAttempt
	if attempt == nil {
		if self.view.dead {
			return errors.New("confirmed replacement exited; run amq launch to recover it")
		}
		return nil
	}
	// Once the replacement owns its ticket, a spent comparison can never block a later
	// launch. An unproven dispatch retains the old anchor until ownership or layout retirement.
	problem := b.changedNeighbor(r, binding, agents, panes, completed)
	if self.view.dead {
		if problem != "" {
			problem += "; "
		}
		problem += "replacement exited before confirmation; run amq launch to recover it"
	}
	completed.RecoveryAttempt = nil
	completed.RecoveryIssue = nil
	if problem != "" {
		completed.RecoveryIssue = &TmuxRecoveryIssue{PreviousGeneration: attempt.PreviousGeneration, Detail: problem}
	}
	if err := writeExecutionTicket(r.Root, lease, completed, false); err != nil {
		return err
	}
	if problem != "" {
		return errors.New(problem)
	}
	return nil
}

func (b *TmuxBackend) changedNeighbor(r ReconcileRequest, binding BindingRecord, agents []plannedAgent, panes map[string]string, target ExecutionTicket) string {
	attempt := target.RecoveryAttempt
	for _, a := range agents {
		handle := a.plan.Handle
		if handle == target.Handle {
			continue
		}
		neighbor, err := b.inspectSeat(r, binding, a, panes[handle], target.Handle)
		if err != nil {
			return fmt.Sprintf("neighbor %s cannot verify its recorded seat: %v", handle, err)
		}
		difference, err := attempt.neighborDifference(neighbor)
		if err != nil {
			return fmt.Sprintf("neighbor %s snapshot is unreadable", handle)
		}
		if difference != "" {
			return fmt.Sprintf("neighbor %s: %s", handle, difference)
		}
	}
	if len(attempt.NeighborSeats)+len(attempt.Neighbors) != len(agents)-1 {
		return "neighbor roster changed since dispatch"
	}
	return ""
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
		return &seatPaneStateChangedError{detail: "pane identity changed before respawn"}
	}
	return nil
}

type seatPaneStateChangedError struct{ detail string }

func (e *seatPaneStateChangedError) Error() string { return e.detail }

// closeDeadSeatPane closes only the positively identified dead target pane in
// one server-side tmux if-shell check, leaving all sibling panes untouched.
func (b *TmuxBackend) closeDeadSeatPane(ctx context.Context, v tmuxSeatView, handle string) error {
	if !validUUID(v.generation) {
		return fmt.Errorf("invalid dead seat pane identity")
	}
	return b.closeDeadSeatPaneAllowEmptyGeneration(ctx, v, handle)
}

// closeDeadSeatPaneAllowEmptyGeneration closes a positively identified dead
// target pane for seat remove, enforcing unconditional #{pane_dead} and exact
// server, container, layout, handle, dead-time, and generation predicates
// (allowing an empty @amq_seat_generation when the pane came from a default
// remain-on-exit-off launch retained externally).
func (b *TmuxBackend) closeDeadSeatPaneAllowEmptyGeneration(ctx context.Context, v tmuxSeatView, handle string) error {
	if !v.dead || !validUUID(v.layout) || (v.generation != "" && !validUUID(v.generation)) || fsq.ValidateHandle(handle) != nil || v.handle != handle || !tmuxPaneID(v.pane) {
		return fmt.Errorf("invalid dead seat pane identity")
	}
	guard := "#{pane_dead}"
	for _, pair := range [][2]string{
		{"pid", strconv.Itoa(v.serverPID)},
		{"start_time", v.epoch},
		{"session_id", v.session},
		{"window_id", v.window},
		{"pane_id", v.pane},
		{"pane_dead_time", v.deadTime},
		{tmuxPaneNonceOption, v.layout},
		{tmuxSeatGenerationOption, v.generation},
		{"@amq_pane_agent", handle},
	} {
		guard = "#{&&:" + guard + ",#{==:#{" + pair[0] + "}," + pair[1] + "}}"
	}
	branch := "kill-pane -t " + v.pane + " ; display-message -p closed"
	ctx, cancel := context.WithTimeout(ctx, backendCommandTimeout)
	defer cancel()
	out, err := b.run(ctx, b.args("if-shell", "-F", "-t", v.pane, guard, branch, "display-message -p refused")...)
	if err != nil {
		return fmt.Errorf("tmux did not confirm closing dead pane %s: %w", v.pane, err)
	}
	if strings.TrimSpace(out) != "closed" {
		return &seatPaneStateChangedError{detail: "pane state changed before closing dead pane " + v.pane}
	}
	return nil
}

// verifyPaneAbsentGlobally proves paneID does not exist anywhere on the bound
// tmux server generation (distinguishing an absent pane from a moved pane).
func (b *TmuxBackend) verifyPaneAbsentGlobally(ctx context.Context, binding BindingRecord, paneID string) (moved bool, err error) {
	if !tmuxPaneID(paneID) {
		return false, fmt.Errorf("invalid pane ID %q", paneID)
	}
	if err := b.validateBindingContext(binding); err != nil {
		return false, err
	}
	epoch, started := parseTmuxEpoch(binding), tmuxServerStart(binding)
	if !positiveTmuxNumber(epoch) || !positiveTmuxNumber(started) {
		return false, errOwnedPaneIdentityUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, backendCommandTimeout)
	defer cancel()
	out, err := b.run(ctx, b.args("list-panes", "-a", "-F", tmuxFormat("pid", "start_time", "pane_id"))...)
	if err != nil {
		if tmuxNoServer(out, b.socketPath(), err) {
			return false, nil
		}
		return false, err
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, tmuxFieldSeparator)
		if len(fields) != 3 || !positiveTmuxNumber(fields[0]) || !positiveTmuxNumber(fields[1]) || !tmuxPaneID(fields[2]) {
			return false, fmt.Errorf("unexpected tmux pane line %q", line)
		}
		if fields[0] == epoch && fields[1] == started && fields[2] == paneID {
			return true, nil
		}
	}
	return false, nil
}

func (b *TmuxBackend) recoverBoundSeats(in seatRecovery) bool {
	switch in.inspection.Status {
	case InspectUnknown:
		if in.request.Config.RecoverExitedSeats && in.binding.Backend == in.selected && b.hasRecoveryTarget(in.request, in.binding) {
			recordSeatRefusal(in.result, errors.New(in.inspection.Evidence))
			for pane, handle := range tmuxPersistedPaneHandles(in.binding) {
				view, err := b.seatView(in.request.Context, pane)
				if err != nil || view.handle != handle || view.layout != in.binding.LaunchNonce {
					recordSeatRefusal(in.result, seatRefusal(handle, fmt.Sprintf("pane %s cannot be verified", pane), err))
					break
				}
			}
			return true
		}
		return false
	case InspectPresent:
		if in.binding.Backend != in.selected || in.binding.Profile != in.detect.Profile.Identity() || !in.request.Config.RecoverExitedSeats {
			return false
		}
		rows := slices.Clone(in.result.Agents)
		handled, err := b.recoverExitedSeat(in.request, in.lease, in.planned, in.binding, in.result)
		if err != nil {
			recordSeatRefusal(in.result, err)
			// The refusal says what stopped the recovery in place. A seat that can
			// never recover in place needs the command that starts it.
			ended := endedBoundSeats(in.request, b, in.binding, rows)
			if len(ended) > 0 && !hasRecoveryAttempt(in.request, ended) && !recoversInPlace(in.request, in.binding, in.planned, ended) {
				causes := make([]string, 0, len(ended))
				for _, seat := range ended {
					causes = append(causes, "seat "+seat.Handle+": "+seat.ended.cause)
				}
				restart := restartEndedSeats(in.request, in.binding, ended, false)
				in.result.Detail, in.result.Restart, in.result.Remedy = strings.Join(causes, "; "), &restart, restart.remedy()
			}
			return true
		}
		return handled
	}
	return false
}
