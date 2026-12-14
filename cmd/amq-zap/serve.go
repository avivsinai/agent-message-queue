package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
)

func zapRunServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	stdio := fs.Bool("stdio", false, "serve one pinned peer on stdin/stdout")
	root := zapRootFlag(fs)
	selector := fs.String("peer", "", "pinned source host for a destination probe")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if !*stdio || fs.NArg() != 0 || *root == "" {
		zapUsage()
		return 2
	}
	if err := zapServe(zapCommandContext(), *root, *selector, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 6
	}
	return 0
}

func zapServe(ctx context.Context, root, selector string, input io.Reader, output io.Writer) error {
	rw := struct {
		io.Reader
		io.Writer
	}{input, output}
	g, marker, err := zapgate.Status(root)
	if errors.Is(err, zapgate.ErrNotBound) && selector != "" {
		conn, peer, err := zapwire.Accept(ctx, root, selector, rw)
		if err != nil {
			return err
		}
		return zapwire.Serve(ctx, conn, peer, zapwire.ServerConfig{
			Unbound: true, Peer: selector,
			ProbeReservation: func(probe zaptx.Probe) (bool, error) {
				_, present, err := amqhome.ReadZapSlotIndex(probe.Env)
				return present, err
			},
		})
	}
	if err != nil {
		return err
	}
	slot, err := zapslot.Load(g.Env)
	if err != nil {
		return err
	}
	if slot.Root != marker.RootPath || slot.Control != marker.Control || slot.Incarnation != marker.Incarnation {
		return errors.New("SLOT_MOVED: registered slot does not match root binding")
	}
	if selector != "" && selector != slot.PeerHostID {
		return zaptx.ErrUnauthorized
	}
	conn, peer, err := zapwire.Accept(ctx, marker.RootPath, slot.PeerHostID, rw)
	if err != nil {
		return err
	}
	d := newDestination(ctx, slot)
	defer func() { _ = d.Close() }()
	cfg := destinationConfig(d)
	configurePullSource(ctx, &cfg, slot)
	return zapwire.Serve(ctx, conn, peer, cfg)
}

func destinationConfig(d *destination) zapwire.ServerConfig {
	slot := d.slot
	d.withPreparer(newRealPreparer(slot))
	cfg := zapwire.ServerConfig{
		Versions: zapwire.LocalVersions(version), Root: slot.Root,
		Slot: zaptx.Slot{Env: slot.Env, Local: slot.Incarnation, Remote: slot.PeerHostID, Peer: slot.PeerHostID, Role: zaptx.Destination},
		Peer: slot.PeerHostID, Incarnation: slot.Incarnation,
		TrackerReachable: trackerReachable(slot.Workspace),
		PendingTransfers: func(source string) ([]xferv3.PendingMetadata, error) {
			host, err := xferv3.ParseHost(source)
			if err != nil {
				return nil, err
			}
			return xferv3.ListTxMetadataForInspection(slot.Root, host)
		},
		ProbeReservation: func(probe zaptx.Probe) (bool, error) {
			current, err := zapslot.Load(probe.Env)
			if errors.Is(err, os.ErrNotExist) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			return current == slot, nil
		},
	}
	cfg.AuthorizeHello = d.AuthorizeHello
	cfg.PreflightOffer = d.PreflightOffer
	cfg.Offer = d.Offer
	cfg.Prepared = d.Prepared
	cfg.Grant = d.Grant
	cfg.Activated = d.Activated
	cfg.Ack = d.Ack
	cfg.Abort = d.Abort
	return cfg
}
