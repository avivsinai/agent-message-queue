package launch

import (
	"context"
	"errors"
	"strconv"
	"strings"
)

// CanPlanStop admits a live process to preflight. A replacement or removal
// cannot use a signal, even if it can ask a provider to exit cooperatively.
func (r StopSeatsRequest) CanPlanStop(provider string) bool {
	return r.StopLive && (HasConditionalStopSeam(provider) || provider == CodexProvider && r.closeBackend != nil)
}

// CheckCodexTerminal ties the actual pane program to the execution ticket.
// A shell running Codex as a child would inherit a terminal left in raw mode.
func (r StopSeatsRequest) CheckCodexTerminal(ctx context.Context, t ExecutionTicket, target LayoutCloseTarget) error {
	if t.Provider != CodexProvider || !t.PreSpawnAcquire || !r.CanPlanStop(t.Provider) || t.State != ExecutionAcknowledged ||
		t.Handle != target.Handle || t.Backend != r.Binding.Backend || t.ExecutionProcess == nil ||
		t.ExecutionProcess.PID <= 1 || t.ExecutionProcess.ProcessStart == "" || t.ExecutionProcess.BootID == "" {
		return errors.New("the launch has no exact Codex process for this terminal")
	}
	layout, resource := t.SeatLayout()
	if layout != r.Binding.LaunchNonce || resource != "" && resource != target.Resource {
		return errors.New("the launch terminal or generation changed")
	}
	if holder := t.SeatExecHolder(); holder != nil && *holder != *t.ExecutionProcess {
		return errors.New("the terminal and launch name different processes")
	}
	cwd, id, err := canonicalDirectory(t.Cwd)
	if err != nil || cwd != t.Cwd || id != t.CwdIdentity {
		return errors.New("the launch folder changed")
	}
	pid := t.ExecutionProcess.PID
	switch b := r.closeBackend.(type) {
	case *TmuxBackend:
		pane, ok := parseTmuxPaneResource(target.Resource)
		if !ok || !positiveTmuxNumber(parseTmuxEpoch(r.Binding)) || !positiveTmuxNumber(tmuxServerStart(r.Binding)) {
			return errors.New("the tmux pane or server identity is missing")
		}
		v, err := b.paneInspection(ctx, pane)
		if err != nil || v.dead || v.panePID != pid || v.handle != t.Handle || v.layout != layout ||
			strconv.Itoa(v.serverPID) != parseTmuxEpoch(r.Binding) || v.epoch != tmuxServerStart(r.Binding) {
			return errors.New("the marked tmux pane does not confirm Codex as its program")
		}
		if a := t.TmuxPane; a != nil && (v.generation != t.LaunchNonce || a.PaneProcess != *t.ExecutionProcess || a.Window != v.window) {
			return errors.New("the retained tmux pane or process changed")
		}
	case *RexBackend:
		id, ok := strings.CutPrefix(target.Resource, rexBlockPrefix)
		window, _, err := parseRexWindowResource(r.Binding)
		if err != nil || !ok || t.RexSeat == nil || t.RexSeat.Block != id || t.RexSeat.Holder == nil ||
			t.RexSeat.Window != window || rexInstancePrefix+t.RexSeat.Instance != r.Binding.InstanceIdentity {
			return errors.New("the Rex pane has no matching launch record")
		}
		inspected, inventory, err := b.inspectInventoryForClose(ctx, r.Binding, &vacantClose{preview: true})
		session, found := inventory.sessionOf(id)
		if err != nil || !found || inspected.Status != InspectPresent || inspected.ActionRequired {
			return errors.New("the bound Rex pane cannot be verified")
		}
		rows, err := b.paneProcesses(ctx, inventory.Instance, session, []string{id})
		if err != nil || rows[id].exited || rows[id].child != pid {
			return errors.New("the Rex pane does not confirm Codex as its program")
		}
	default:
		return errors.New("this backend cannot verify and close an exited Codex terminal")
	}
	return nil
}
