package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/commanddial"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
)

// pullDestination runs the ordinary destination exchange after the peer
// accepted the role reversal. csdt.16 owns that implementation; until it
// lands the command reports the missing driver instead of pretending to
// complete a transfer.
var pullDestination = func(ctx context.Context, conn *zapwire.Conn, hello zaptx.Hello) error {
	return errors.New("NOT_SUPPORTED: pull destination driver is not installed yet (csdt.16)")
}

func zapRunPull(args []string, jsonOut bool) int {
	env, peer, err := parsePullArgs(args)
	if err != nil {
		return reportRootError(err, exitcode.ExitUsage, jsonOut)
	}
	if err := pullTransfer(context.Background(), env, peer); err != nil {
		code := exitcode.ExitActionRequired
		if errors.Is(err, context.DeadlineExceeded) || commanddial.IsIdleTimeout(err) {
			code = exitcode.ExitTimeout
		}
		return reportRootError(err, code, jsonOut)
	}
	if jsonOut {
		return zapPrintJSON(map[string]string{"env": env, "from": peer, "state": "pulled"})
	}
	fmt.Printf("pulled %s from %s\n", env, peer)
	return 0
}

// parsePullArgs accepts ENV --from HOST, mirroring plan's ENV --to HOST.
func parsePullArgs(args []string) (string, string, error) {
	if len(args) == 0 || fsq.ValidateHandle(args[0]) != nil {
		return "", "", fmt.Errorf("expected pull ENV --from HOST")
	}
	fs := flag.NewFlagSet("pull", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	from := fs.String("from", "", "source host (required)")
	if err := fs.Parse(args[1:]); err != nil {
		return "", "", err
	}
	if fs.NArg() != 0 || bridge.ValidateHost(*from) != nil {
		return "", "", fmt.Errorf("expected pull ENV --from HOST")
	}
	return args[0], *from, nil
}

// pullTransfer dials the source host, asks for the role reversal and runs
// the destination exchange. Local evidence, not the frame, decides which
// slot and incarnation this host offers as the destination.
func pullTransfer(ctx context.Context, env, peer string) error {
	slot, err := zapslot.Load(env)
	if err != nil {
		return err
	}
	g, m, err := zapgate.Status(slot.Root)
	if err != nil {
		return err
	}
	if slot.PeerHostID != peer || m.Control != slot.Control || m.Env != env || m.Incarnation != slot.Incarnation || m.RootPath != slot.Root {
		return fmt.Errorf("NOT_AUTHORIZED: destination or source binding differs from the registered slot")
	}
	if g.Env != env {
		return fmt.Errorf("SLOT_MOVED: local slot binding is unavailable")
	}
	// The destination offers its own reserved epoch from local evidence; the
	// source compares it against its own history and never synthesizes it.
	history, err := zaptx.NextHistory(slot.Root)
	if err != nil {
		return err
	}
	pull := zaptx.Pull{Proto: zapwire.Protocol, Env: env, DstSlot: slot.Incarnation, Epoch: history.Epoch, Versions: zapwire.LocalVersions(version)}
	return zapwire.DialConfigured(ctx, slot.Root, peer, func(ctx context.Context, conn zaptx.Peer) error {
		wire, ok := conn.(*zapwire.Conn)
		if !ok {
			return errors.New("PROTO_MISMATCH: pull requires the zap wire connection")
		}
		hello, err := wire.Pull(ctx, pull)
		if err != nil {
			return err
		}
		// Revalidate gate, epoch, tracker and bindings against the source Hello
		// before the destination answers hello_ok.
		if hello.Env != env || hello.DstSlot != slot.Incarnation || hello.Role != zaptx.Source || hello.Epoch != history.Epoch+1 || hello.Predecessor != history.GrantHash {
			return errors.New("NOT_AUTHORIZED: source hello does not match the pull reservation")
		}
		return pullDestination(ctx, wire, hello)
	})
}
