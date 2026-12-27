package zapwire

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/commanddial"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

const FrameIdleTimeout = 60 * time.Second

// DialConfigured reuses the operator's saved command, remote paths and PATH.
// The zap companion is installed beside the configured amq-bridge binary.
func DialConfigured(ctx context.Context, root, peerName string, exchange func(context.Context, zaptx.Peer) error) error {
	return dialConfigured(ctx, root, peerName, "", exchange)
}

// DialProbe supplies a pinned key selector for an unbound destination.
// Only a probe can suggest registration, never recovery or a transfer retry.
func DialProbe(ctx context.Context, root, peerName, env string, exchange func(context.Context, zaptx.Peer) error) error {
	return dialConfigured(ctx, root, peerName, env, exchange)
}

func dialConfigured(ctx context.Context, root, peerName, env string, exchange func(context.Context, zaptx.Peer) error) error {
	cfg, err := bridge.LoadDialConfig(root, peerName)
	if err != nil {
		return err
	}
	args := append([]string(nil), cfg.Argv[1:]...)
	args = append(args, filepath.Join(filepath.Dir(cfg.RemoteBin), "amq-zap"), "serve", "--stdio", "--root", cfg.RemoteRoot)
	var host string
	if env != "" {
		host, err = bridge.LoadHostID(root)
		if err != nil {
			return err
		}
		args = append(args, "--peer", host)
	}
	err = Dial(ctx, commanddial.Config{Argv: cfg.Argv, Path: cfg.Path}, args, root, peerName, exchange)
	if env == "" {
		return err
	}
	return probeError(err, env, cfg.RemoteRoot, host)
}

const slotNotRegistered = "SLOT_NOT_REGISTERED"

func probeError(err error, env, remoteRoot, host string) error {
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Code != slotNotRegistered {
		return err
	}
	// Never copy shell instructions from the remote peer.
	return &Refusal{Code: slotNotRegistered, Line: fmt.Sprintf("run on the destination: amq-zap slot add %s --root %s --workspace DIR --control DIR --peer %s", hookfile.ShellQuote(env), hookfile.ShellQuote(remoteRoot), hookfile.ShellQuote(host))}
}

// Dial starts an operator-selected amq-zap serve --stdio command and performs
// a pinned-peer Noise handshake before invoking exchange. There is no total
// transfer deadline; commanddial applies the idle bound to each frame read.
func Dial(ctx context.Context, cfg commanddial.Config, remoteArgs []string, localRoot, peerName string, exchange func(context.Context, zaptx.Peer) error) error {
	peerHost, err := xferv3.ParseHost(peerName)
	if err != nil {
		return err
	}
	pairing, err := loadPairing(localRoot, peerHost)
	if err != nil {
		return err
	}
	key, err := bridge.LoadIdentity(localRoot)
	if err != nil {
		return err
	}
	static, err := xferv3.StaticFromSeed(key.Private.Seed())
	if err != nil {
		return err
	}
	return commanddial.Exchange(ctx, cfg, remoteArgs, commanddial.Options{IdleTimeout: FrameIdleTimeout, PreserveChildExit: true}, func(ctx context.Context, rw io.ReadWriter) error {
		session, err := xferv3.Dial(rw, static, pairing.X25519, rand.Reader)
		if err != nil {
			return fmt.Errorf("zap pinned-peer handshake: %w", err)
		}
		return exchange(ctx, NewConn(session))
	})
}

func loadPairing(root string, host xferv3.Host) (xferv3.Pairing, error) {
	pairing, err := xferv3.LoadPairing(root, host)
	var half *xferv3.HalfPairingError
	switch {
	case errors.As(err, &half):
		return xferv3.Pairing{}, errors.New("PEER_NOT_PINNED: " + half.Reason())
	case errors.Is(err, xferv3.ErrNoPeer):
		return xferv3.Pairing{}, errors.New("PEER_NOT_PINNED: run amq-bridge peer add --root ROOT --from-line LINE --confirm-fingerprint FINGERPRINT")
	}
	return pairing, err
}

// Accept performs the server half of the pinned-peer handshake. The caller
// supplies local slot authorization and frame handling after this succeeds.
func Accept(ctx context.Context, root, peerName string, rw io.ReadWriter) (*Conn, xferv3.Host, error) {
	key, err := bridge.LoadIdentity(root)
	if err != nil {
		return nil, xferv3.Host{}, err
	}
	_, err = bridge.LoadHostID(root)
	if err != nil {
		return nil, xferv3.Host{}, err
	}
	peerHost, err := xferv3.ParseHost(peerName)
	if err != nil {
		return nil, xferv3.Host{}, err
	}
	pairing, err := loadPairing(root, peerHost)
	if err != nil {
		return nil, xferv3.Host{}, err
	}
	static, err := xferv3.StaticFromSeed(key.Private.Seed())
	if err != nil {
		return nil, xferv3.Host{}, err
	}
	session, err := xferv3.Accept(rw, static, pairing.X25519, rand.Reader)
	if err != nil {
		return nil, xferv3.Host{}, fmt.Errorf("zap pinned-peer handshake: %w", err)
	}
	return NewConn(session), pairing.Host, nil
}
