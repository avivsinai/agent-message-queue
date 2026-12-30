package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge/link"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
)

type pairPipe struct {
	in  *bufio.Reader
	out io.Writer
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

// Keep credentials off the child command line, environment and diagnostic
// streams. Only the verified local transport helper receives these pipes.
func withPairPipe(req linkipc.PairOpen, run func(pairPipe) error) error {
	exe, err := link.SetupProgram("amq-link", version)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(req.Expires, 0))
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
	if err := cmd.Start(); err != nil {
		return err
	}
	pipe := pairPipe{bufio.NewReaderSize(r, linkipc.PairFrameLimit), w}
	err = pipe.send(req)
	clear(req.GuestSeed)
	if err == nil {
		err = run(pipe)
	}
	_ = w.Close()
	if err != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if err != nil {
		return err
	}
	if waitErr != nil {
		return errors.New("pairing transport stopped before confirmation; verify both links before retrying")
	}
	return nil
}
