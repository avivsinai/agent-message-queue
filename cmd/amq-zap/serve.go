package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
)

// Slot is the command-local projection of a registry entry. Transport facts
// stay here, out of the persistent zaptx transaction model.
type Slot struct {
	zaptx.Slot
	Root             string
	Incarnation      string
	TrackerReachable func(context.Context, string) bool
}

// SlotLoader supplies the operator's registered slot facts. The persistent
// registry adapter belongs to the slot integration, not this wire package.
type SlotLoader interface {
	Load(env string) (Slot, error)
}

// zapServeSlots is nil until the registry integration supplies a loader.
var zapServeSlots SlotLoader

func zapRunServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	stdio := fs.Bool("stdio", false, "serve one pinned peer on stdin/stdout")
	root := zapRootFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if !*stdio || fs.NArg() != 0 || *root == "" {
		zapUsage()
		return 2
	}
	if err := zapServe(context.Background(), *root, os.Stdin, os.Stdout, zapServeSlots); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 6
	}
	return 0
}

func zapServe(ctx context.Context, root string, input io.Reader, output io.Writer, loader SlotLoader) error {
	if loader == nil {
		return errors.New("SLOT_NOT_REGISTERED: persistent slot lookup is not configured")
	}
	g, marker, err := zapgate.Status(root)
	if err != nil {
		return err
	}
	slot, err := loader.Load(g.Env)
	if err != nil {
		return err
	}
	if slot.Env != marker.Env || slot.Root != marker.RootPath || slot.Local != marker.Incarnation {
		return errors.New("SLOT_MOVED: registered slot does not match root binding")
	}
	if slot.TrackerReachable == nil || slot.Incarnation == "" {
		return errors.New("SLOT_INVALID: incomplete slot projection")
	}
	conn, peer, err := zapwire.Accept(ctx, marker.RootPath, slot.Peer, struct {
		io.Reader
		io.Writer
	}{input, output})
	if err != nil {
		return err
	}
	return zapwire.Serve(ctx, conn, peer, zapwire.ServerConfig{
		Versions: zapwire.LocalVersions(version), Root: slot.Root, Slot: slot.Slot,
		Peer: slot.Peer, Incarnation: slot.Incarnation,
		TrackerReachable: slot.TrackerReachable,
		ProbeReservation: func(probe zaptx.Probe) (bool, error) {
			current, err := loader.Load(probe.Env)
			return err == nil && current.Slot == slot.Slot && current.Root == slot.Root && current.Incarnation == slot.Incarnation, nil
		},
	})
}
