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

// TransferHandler supplies transaction evidence and mutations. Z4c owns that
// integration; the stdio server still handles read-only probes without it.
type TransferHandler interface {
	AuthorizeHello(peer string, request zaptx.Hello) error
	PreflightOffer(zaptx.Offer) error
	Offer(zaptx.Offer, io.Reader) error
	Prepared() (zaptx.Prepared, error)
	Grant(zaptx.Grant) error
	Activated(zaptx.Activated) (zaptx.Activated, error)
	Ack(string) error
	Abort(string) error
}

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
	if err := zapServe(zapCommandContext(), *root, *selector, os.Stdin, os.Stdout, nil); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 6
	}
	return 0
}

func zapServe(ctx context.Context, root, selector string, input io.Reader, output io.Writer, transfers TransferHandler) error {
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
			return xferv3.ListTxMetadataForInspection(root, host)
		},
		AuthorizeHello: func(peer string, request zaptx.Hello) error {
			current, err := zapslot.Load(request.Env)
			if err != nil || current != slot {
				return zaptx.ErrConflict
			}
			local := zaptx.Slot{Env: slot.Env, Local: slot.Incarnation, Remote: request.SrcSlot, Peer: slot.PeerHostID, Role: zaptx.Destination}
			if request.Role == zaptx.Destination {
				local.Role = zaptx.Source
				local.Remote = request.DstSlot
			}
			return zaptx.AuthorizeHello(root, peer, request, local)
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
	if transfers != nil {
		cfg.AuthorizeHello = transfers.AuthorizeHello
		cfg.PreflightOffer = transfers.PreflightOffer
		cfg.Offer = transfers.Offer
		cfg.Prepared = transfers.Prepared
		cfg.Grant = transfers.Grant
		cfg.Activated = transfers.Activated
		cfg.Ack = transfers.Ack
		cfg.Abort = transfers.Abort
	}
	return zapwire.Serve(ctx, conn, peer, cfg)
}
