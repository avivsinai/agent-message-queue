package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/commanddial"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapprocess"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
)

func zapRunPlan(args []string, jsonOut bool) int {
	env, peer, waivers, err := parseTransferArgs("plan", args)
	if err != nil {
		return reportRootError(err, exitcode.ExitUsage, jsonOut)
	}
	p, err := planTransfer(zapCommandContext(), env, peer, waivers, nil)
	if err != nil {
		code := exitcode.ExitActionRequired
		if errors.Is(err, context.DeadlineExceeded) || commanddial.IsIdleTimeout(err) {
			code = exitcode.ExitTimeout
		}
		return reportRootError(err, code, jsonOut)
	}
	if jsonOut {
		return zapPrintJSON(p)
	}
	fmt.Printf("plan %s to %s, version %s, source %s, destination %s, root %q\n",
		p.Scope.Env, p.Peer, p.Version, p.Source.State, p.Destination.Gate.State, p.Scope.Root)
	for _, repo := range p.Scope.Repositories {
		for _, wt := range p.Repositories[repo.ID] {
			fmt.Printf("%q %q HEAD %s branch %q changed %d ignored %q\n", repo.ID, wt.Path, wt.Head, wt.Branch, wt.Changed, wt.Ignored)
		}
	}
	for _, handoff := range p.Handoffs {
		if handoff.Waived {
			fmt.Printf("handoff %s:%s waived\n", handoff.Root, handoff.Seat)
		} else {
			fmt.Printf("handoff %s:%s %s\n", handoff.Root, handoff.Seat, handoff.ID)
		}
	}
	if p.RemoteStays {
		fmt.Println("AMQ Remote stays on this computer; connect again on the destination with amq-remote attach --self")
	}
	if p.Destination.PendingTransfers == nil {
		fmt.Println("peer did not report pending transfers")
	} else {
		for _, transfer := range p.Destination.PendingTransfers.Transfers {
			fmt.Printf("peer transfer %s age %s\n", transfer.ID, transfer.Age.Round(time.Second))
		}
	}
	fmt.Printf("sessions %q seats %q tracker %s records %v\n", p.Scope.Sessions, p.Scope.Seats, p.Scope.Tracker.Kind, p.Classes)
	return 0
}

func planTransfer(ctx context.Context, env, peer string, waivers map[zapstate.Handoff]bool, push *zapslot.Slot) (planReport, error) {
	p := planReport{Peer: peer, Version: version}
	slot, err := zapslot.Load(env)
	if err != nil {
		return p, err
	}
	m, err := p.inspectSource(ctx, slot)
	if err != nil {
		return p, err
	}
	history, err := zaptx.Observe(m, p.Source)
	if err != nil {
		return p, err
	}
	// An older version could register another peer. A push to it can never begin.
	if history.Peer != "" && history.Peer != peer {
		return p, fmt.Errorf("%w: the queue moved with the host %s, not %s; run amq-zap slot remove %s; then: %s", zaptx.ErrConflict,
			history.Peer, peer, env, slotAddCommand(env, slot.Root, hookfile.ShellQuote(slot.Workspace), slot.Control, history.Peer))
	}
	if !history.Fenced {
		if err := zapprocess.CheckWriters(ctx, slot.Root, slot.Created); err != nil {
			return p, err
		}
	}
	if push == nil {
		if err := p.inspectLocal(ctx, slot, m, waivers); err != nil {
			return p, nameWaiver(err)
		}
	}
	probe := zaptx.Probe{Proto: 1, Env: env, SrcSlot: slot.Incarnation, TrackerRemote: p.Scope.Tracker.Remote}
	var dst zaptx.ProbeOK
	err = zapwire.DialProbe(ctx, slot.Root, peer, env, func(ctx context.Context, conn zaptx.Peer) error {
		var probeErr error
		dst, probeErr = conn.Probe(ctx, probe)
		if probeErr != nil || dst.Versions["zap_pending_transfers"] != "1" {
			return probeErr
		}
		wire, ok := conn.(interface {
			PendingTransfers(context.Context) (*zaptx.ProbeTransfers, error)
		})
		if !ok {
			return fmt.Errorf("PROTO_MISMATCH: peer advertised pending transfers without page support")
		}
		p.Destination.PendingTransfers, probeErr = wire.PendingTransfers(ctx)
		return probeErr
	})
	if err != nil {
		return p, nameSettled(slot.Root, peer, history, err)
	}
	if err := p.checkDestination(m, dst); err != nil {
		return p, err
	}
	if push != nil {
		if *push != slot {
			return p, zapslot.ErrMoved
		}
		if err := p.settlePush(slot); err != nil {
			return p, err
		}
		if err := p.inspectLocal(ctx, slot, m, waivers); err != nil {
			return p, nameWaiver(err)
		}
	}
	return p, nil
}

func (p *planReport) inspectLocal(ctx context.Context, slot zapslot.Slot, m zapgate.Marker, waivers map[zapstate.Handoff]bool) error {
	if err := p.inspectQueue(m); err != nil {
		return err
	}
	if err := p.inspectGit(ctx, slot.Workspace, slot.Control); err != nil {
		return err
	}
	if err := p.Scope.checkTracker(ctx, slot.Workspace); err != nil {
		return err
	}
	var err error
	p.Handoffs, err = planHandoffs(slot.Root, p.roots, waivers)
	return err
}

func (p *planReport) inspectSource(ctx context.Context, slot zapslot.Slot) (zapgate.Marker, error) {
	env, peer := slot.Env, p.Peer
	g, m, err := zapgate.Status(slot.Root)
	if err != nil {
		return zapgate.Marker{}, err
	}
	if slot.PeerHostID != peer || m.Control != slot.Control || m.Env != env || m.Incarnation != slot.Incarnation || m.RootPath != slot.Root {
		return zapgate.Marker{}, fmt.Errorf("NOT_AUTHORIZED: destination or source binding differs from the registered slot")
	}
	p.Source = g
	if g.State != zapgate.StateOpen || g.Reason != "" {
		return zapgate.Marker{}, fmt.Errorf("UNSETTLED_STATE: source gate is not open")
	}
	if stage, err := zapgate.ReadStage(m, g); err != nil || stage != nil {
		return zapgate.Marker{}, unsettled("offline stage")
	}
	p.Scope, err = loadPlanScope(ctx, slot.Workspace, env, slot.Root)
	if err != nil {
		return zapgate.Marker{}, err
	}
	return m, nil
}
