package launch

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const tmuxSeatCommandOption = "@amq_seat_command"
const tmuxSeatGenerationOption = "@amq_seat_generation"

// TmuxSeatProcess ties a managed exec to the pane process that actually
// started it. tmux no longer exposes pane_pid once the pane has exited.
type TmuxSeatProcess struct {
	Session     string         `json:"session"`
	Window      string         `json:"window"`
	Pane        string         `json:"pane"`
	LayoutNonce string         `json:"layout_nonce"`
	Server      HolderIdentity `json:"server"`
	PaneProcess HolderIdentity `json:"pane_process"`
	Exec        HolderIdentity `json:"exec"`
}

func (a TmuxSeatProcess) validate() error {
	if !validUUID(a.LayoutNonce) || !tmuxPaneID(a.Pane) || !tmuxObjectID(a.Session, '$') || !tmuxObjectID(a.Window, '@') {
		return fmt.Errorf("invalid managed tmux pane identity")
	}
	for _, holder := range []HolderIdentity{a.Server, a.PaneProcess, a.Exec} {
		if holder.PID <= 0 || holder.ProcessStart == "" || CompareBootID(holder.BootID, a.Server.BootID) != BootIDMatch || holder.PIDNamespace != a.Server.PIDNamespace {
			return fmt.Errorf("incomplete managed tmux process identity")
		}
	}
	return nil
}

type tmuxSeatView struct {
	session, window, pane, handle, layout, generation string
	serverPID, panePID                                int
	dead                                              bool
	deadTime                                          string
	epoch                                             string
}

func (b *TmuxBackend) seatView(ctx context.Context, pane string) (tmuxSeatView, error) {
	var v tmuxSeatView
	if !tmuxPaneID(pane) {
		return v, fmt.Errorf("invalid pane ID")
	}
	ctx, cancel := context.WithTimeout(ctx, backendCommandTimeout)
	defer cancel()
	out, err := b.run(ctx, b.args("display-message", "-p", "-t", pane, tmuxFormat("session_id", "window_id", "pane_id", "@amq_pane_agent", tmuxPaneNonceOption, tmuxSeatGenerationOption, "pid", "pane_pid", "pane_dead", "pane_dead_time", "remain-on-exit", "start_time")+"|#{==:#{pane_start_command},#{"+tmuxSeatCommandOption+"}}")...)
	if err != nil {
		return v, err
	}
	f := strings.Split(strings.TrimSuffix(out, "\n"), tmuxFieldSeparator)
	if len(f) != 13 || f[12] != "1" || f[2] != pane || !tmuxObjectID(f[0], '$') || !tmuxObjectID(f[1], '@') || f[10] != "on" {
		return v, fmt.Errorf("retained pane identity unavailable for %s", pane)
	}
	v = tmuxSeatView{session: f[0], window: f[1], pane: pane, handle: f[3], layout: f[4], generation: f[5], epoch: f[11]}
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
		v.deadTime = f[9]
		if _, err = strconv.ParseUint(v.deadTime, 10, 64); err != nil {
			return v, fmt.Errorf("missing pane exit time")
		}
	case "0":
		v.panePID, err = strconv.Atoi(f[7])
		if err != nil || v.panePID <= 0 {
			return v, fmt.Errorf("missing pane process")
		}
	default:
		return v, fmt.Errorf("unknown pane state")
	}
	return v, nil
}

func activeSeatOpReplaceMatches(root *fsq.DeliveryRoot, handle, nonce string) bool {
	j, present, err := loadOptionalJournal(root)
	if err != nil || !present || j.SeatOp == nil {
		return false
	}
	op := j.SeatOp
	return op.Operation == SeatOpReplace && op.Handle == handle && op.SeatNonce == nonce &&
		(op.Phase == SeatOpPhaseIntent || op.Phase == SeatOpPhaseMutated)
}

func tmuxPaneAuthorizedForTicket(root *fsq.DeliveryRoot, binding BindingRecord, ticket ExecutionTicket, pane string) bool {
	if tmuxPersistedPaneHandles(binding)[pane] == ticket.Handle {
		return true
	}
	j, present, err := loadOptionalJournal(root)
	if err != nil || !present || j.SeatOp == nil {
		return false
	}
	op := j.SeatOp
	if op.Operation != SeatOpReplace || op.Handle != ticket.Handle || op.SeatNonce != ticket.LaunchNonce {
		return false
	}
	if op.Phase == SeatOpPhaseMutated {
		return op.NewResource == tmuxPaneResource(pane)
	}
	return op.Phase == SeatOpPhaseIntent
}

func bindTmuxSeatProcess(root *fsq.DeliveryRoot, lease *Lease, ticket *ExecutionTicket) error {
	b := NewTmuxBackend("tmux")
	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	binding, err := LoadBinding(root)
	if err != nil {
		return err
	}
	if err = b.validateBindingContext(binding); err != nil {
		return err
	}
	pane := os.Getenv("TMUX_PANE")
	if !tmuxPaneAuthorizedForTicket(root, binding, *ticket, pane) {
		return fmt.Errorf("seat %s has no binding for pane %s", ticket.Handle, pane)
	}
	var v tmuxSeatView
	if ticket.RecoverExitedSeat {
		v, err = b.seatView(ctx, pane)
	} else {
		v, err = b.paneInspection(ctx, pane)
	}
	if err != nil {
		return err
	}
	if tmuxPersistedPaneHandles(binding)[pane] != ticket.Handle {
		v = b.inBoundSession(ctx, binding, v)
	}
	if v.dead || v.handle != ticket.Handle || v.generation != ticket.LaunchNonce || v.layout != binding.LaunchNonce || strconv.Itoa(v.serverPID) != parseTmuxEpoch(binding) {
		return fmt.Errorf("seat %s pane %s generation differs from its binding", ticket.Handle, pane)
	}
	server, err := HolderOf(v.serverPID)
	if err != nil {
		return err
	}
	parent, err := HolderOf(v.panePID)
	if err != nil {
		return err
	}
	holder, err := HolderOf(os.Getpid())
	if err != nil {
		return err
	}
	if CompareBootID(server.BootID, holder.BootID) != BootIDMatch || !RunsUnderProcess(parent) {
		return fmt.Errorf("seat %s cannot bind exec to pane process", ticket.Handle)
	}
	anchor := TmuxSeatProcess{Session: v.session, Window: v.window, Pane: pane, LayoutNonce: v.layout, Server: server, PaneProcess: parent, Exec: holder}
	if ticket.TmuxPane != nil {
		if *ticket.TmuxPane != anchor {
			return fmt.Errorf("seat %s already has a different managed exec", ticket.Handle)
		}
		return nil
	}
	ticket.TmuxPane = &anchor
	return writeExecutionTicket(root, lease, *ticket, false)
}
