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
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

const FrameIdleTimeout = 60 * time.Second

// DialConfigured reuses the operator's saved command, remote paths and PATH.
// The zap companion is installed beside the configured amq-bridge binary.
func DialConfigured(ctx context.Context, root, peerName string, exchange func(context.Context, zaptx.Peer) error) error {
	cfg, err := bridge.LoadDialConfig(root, peerName)
	if err != nil {
		return err
	}
	args := append([]string(nil), cfg.Argv[1:]...)
	args = append(args, filepath.Join(filepath.Dir(cfg.RemoteBin), "amq-zap"), "serve", "--stdio", "--root", cfg.RemoteRoot)
	return Dial(ctx, commanddial.Config{Argv: cfg.Argv, Path: cfg.Path}, args, root, peerName, exchange)
}

// Dial starts an operator-selected amq-zap serve --stdio command and performs
// a pinned-peer Noise handshake before invoking exchange. There is no total
// transfer deadline; commanddial applies the idle bound to each frame read.
func Dial(ctx context.Context, cfg commanddial.Config, remoteArgs []string, localRoot, peerName string, exchange func(context.Context, zaptx.Peer) error) error {
	peerHost, err := xferv3.ParseHost(peerName)
	if err != nil {
		return err
	}
	peer, err := xferv3.LoadPeer(localRoot, peerHost)
	if err != nil {
		if errors.Is(err, xferv3.ErrNoPeer) {
			return errors.New("PEER_NOT_PINNED: run amq-bridge peer add --root ROOT --from-line LINE --confirm-fingerprint FINGERPRINT")
		}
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
		session, err := xferv3.Dial(rw, static, peer.X25519Public(), rand.Reader)
		if err != nil {
			return fmt.Errorf("zap pinned-peer handshake: %w", err)
		}
		return exchange(ctx, NewConn(session))
	})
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
	peer, err := xferv3.LoadPeer(root, peerHost)
	if err != nil {
		if errors.Is(err, xferv3.ErrNoPeer) {
			return nil, xferv3.Host{}, errors.New("PEER_NOT_PINNED: run amq-bridge peer add --root ROOT --from-line LINE --confirm-fingerprint FINGERPRINT")
		}
		return nil, xferv3.Host{}, err
	}
	static, err := xferv3.StaticFromSeed(key.Private.Seed())
	if err != nil {
		return nil, xferv3.Host{}, err
	}
	session, err := xferv3.Accept(rw, static, peer.X25519Public(), rand.Reader)
	if err != nil {
		return nil, xferv3.Host{}, fmt.Errorf("zap pinned-peer handshake: %w", err)
	}
	return NewConn(session), peer.Host(), nil
}
