package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge/link"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
)

type pairPipe struct {
	in      *bufio.Reader
	out     io.Writer
	applied *setupPeer
}

func (p pairPipe) send(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return errInvite
	}
	defer clear(data)
	return linkipc.WritePairLine(p.out, data)
}

func (p pairPipe) read() ([]byte, error) {
	line, err := linkipc.PairLine(p.in)
	if err != nil {
		return nil, errInvite
	}
	return line, nil
}

// Record only a successful local publication. The helper exits successfully
// after exchanging the receipt over the authenticated stream.
func (p *pairPipe) confirm(ctx context.Context, peer setupPeer, expires int64) error {
	if err := peer.applyBefore(ctx, time.Unix(expires, 0)); err != nil {
		return err
	}
	p.applied = &peer
	return linkipc.WritePairLine(p.out, []byte(linkipc.PairReady))
}

func (p *pairPipe) finish(cancelled bool, err error) error {
	peer := p.applied
	if peer == nil {
		if cancelled && !errors.As(err, new(saveError)) {
			return errors.New("invitation cancelled; nothing was linked")
		}
		return err
	}
	host := peer.line.Host
	if err != nil {
		if !peer.binding.Invitation.Issuer {
			// The server may have consumed the receipt before the stream broke.
			return fmt.Errorf("%w. Link to %s (%s) saved here, but the server did not confirm. Check the server. To unlink, run %s", err, host, peer.line.Fingerprint(), link.UnlinkCommand(peer.binding.Root, host))
		}
		return peer.unconfirmed(err)
	}
	fmt.Printf("Linked to %s through the pinned relay. Peer fingerprint: %s\nTo unlink, run %s\n", host, peer.line.Fingerprint(), link.UnlinkCommand(peer.binding.Root, host))
	return nil
}

func (peer setupPeer) unconfirmed(err error) error {
	host := peer.line.Host
	remove := link.UnlinkCommand(peer.binding.Root, host)
	if peer.before.bound {
		return fmt.Errorf("%w. The existing link to %s was unchanged. To unlink, run %s", err, host, remove)
	}
	if undo := peer.rollback(); undo != nil {
		return fmt.Errorf("%w. Could not roll back %s (%s): %w. Check the peer and run %s", err, host, peer.line.Fingerprint(), undo, remove)
	}
	return fmt.Errorf("%w. No link to %s remains here. Check the other computer before trying again", err, host)
}

// Keep credentials off the child command line, environment and diagnostic
// streams. Only the verified local transport helper receives these pipes.
func withPairPipe(parent context.Context, req linkipc.PairOpen, run func(*pairPipe) error) error {
	exe, err := link.SetupProgram("amq-link", version)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithDeadline(parent, time.Unix(req.Expires, 0))
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "pair")
	cmd.WaitDelay = time.Second
	w, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer func() { _ = w.Close() }()
	r, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cancelled := func() bool { return errors.Is(parent.Err(), context.Canceled) }
	if err := cmd.Start(); err != nil {
		return new(pairPipe).finish(cancelled(), err)
	}
	pipe := &pairPipe{in: bufio.NewReaderSize(r, linkipc.PairFrameLimit), out: w}
	err = pipe.send(req)
	clear(req.GuestSeed)
	if err == nil {
		err = run(pipe)
	}
	_ = w.Close()
	if err != nil {
		cancel()
	}
	if waitErr := cmd.Wait(); err == nil && waitErr != nil {
		err = errors.New("pairing transport stopped before confirmation")
	}
	return pipe.finish(cancelled(), err)
}
