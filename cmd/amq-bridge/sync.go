package main

import (
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"io"
	"os"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func runSync(args []string) error {
	fs := flag.NewFlagSet("amq-bridge sync", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", os.Getenv(sessionpin.EnvRoot), "local AMQ root")
	peerName := fs.String("peer", "", "peer host")
	all := fs.Bool("all", false, "sync every pinned peer")
	stdio := fs.Bool("stdio", false, "use stdin/stdout as the pipe")
	dial := fs.Bool("dial", false, "dial the configured transport command")
	timeout := fs.Duration("timeout", 0, "dial exchange timeout override (default: configured value)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*root) == "" {
		return fmt.Errorf("bridge root is required")
	}
	lease, err := zapgate.AcquireWriterLease(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return err
	}
	defer lease.Release()
	if *all && *peerName != "" {
		return usageError("--peer and --all cannot be combined")
	}
	if !*all && strings.TrimSpace(*peerName) == "" {
		return usageError("--peer or --all is required")
	}
	if *stdio == *dial {
		return usageError("sync needs exactly one of --stdio or --dial")
	}
	if *all {
		peers, err := xferv3.ListPeers(*root)
		if err != nil {
			return err
		}
		if len(peers) != 1 {
			return fmt.Errorf("single-peer sync --all needs exactly one peer")
		}
		*peerName = peers[0].Host().String()
	}
	host, err := xferv3.ParseHost(*peerName)
	if err != nil {
		return err
	}
	if err := requirePeerFile(*root, host); err != nil {
		return err
	}
	lock, err := acquireExchangeLock(*root, *peerName)
	if err != nil {
		return err
	}
	defer lock.Close()
	if *dial {
		cfg, err := bridge.LoadDialConfig(*root, *peerName)
		if errors.Is(err, bridge.ErrDialNotConfigured) {
			return commandError{code: 3, err: err}
		}
		if err != nil {
			return err
		}
		if *timeout > 0 {
			cfg.Timeout = *timeout
		}
		return runDialExchange(*root, *peerName, cfg)
	}
	return syncStdio(*root, *peerName, true, os.Stdin, os.Stdout)
}

func runListen(args []string) error {
	fs := flag.NewFlagSet("amq-bridge listen", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", os.Getenv(sessionpin.EnvRoot), "local AMQ root")
	peerName := fs.String("peer", "", "expected peer host")
	stdio := fs.Bool("stdio", false, "use stdin/stdout as the pipe")
	timeout := fs.Duration("timeout", 0, "idle input timeout (0 disables it)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*root) == "" {
		return fmt.Errorf("bridge root is required")
	}
	lease, err := zapgate.AcquireWriterLease(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return err
	}
	defer lease.Release()
	if strings.TrimSpace(*peerName) == "" {
		return usageError("--peer is required")
	}
	if !*stdio {
		return fmt.Errorf("listen needs --stdio until a pipe command is configured")
	}
	if *timeout < 0 {
		return usageError("--timeout cannot be negative")
	}
	host, err := xferv3.ParseHost(*peerName)
	if err != nil {
		return err
	}
	if err := requirePeerFile(*root, host); err != nil {
		return err
	}
	lock, err := acquireExchangeLock(*root, *peerName)
	if err != nil {
		return err
	}
	defer lock.Close()
	if *timeout == 0 {
		return syncStdio(*root, *peerName, false, os.Stdin, os.Stdout)
	}
	return listenWithIdleTimeout(*root, *peerName, *timeout)
}

type idleResetReader struct {
	reader io.Reader
	reset  func()
}

func (r *idleResetReader) Read(buf []byte) (int, error) {
	n, err := r.reader.Read(buf)
	if n > 0 {
		r.reset()
	}
	return n, err
}

func syncStdio(root, peerName string, initiator bool, in io.Reader, out io.Writer) error {
	state, err := loadHostState(root, peerName)
	if err != nil {
		return err
	}
	rw := struct {
		io.Reader
		io.Writer
	}{in, out}
	var sess *xferv3.Session
	if initiator {
		sess, err = xferv3.Dial(rw, state.Static, state.Snap.X25519, rand.Reader)
	} else {
		sess, err = xferv3.Accept(rw, state.Static, state.Snap.X25519, rand.Reader)
	}
	if err != nil {
		return err
	}
	return xferv3.Round(sess, state, initiator)
}

// requirePeerFile refuses early when the peer file is missing. loadHostState
// loads the complete pairing for the exchange.
func requirePeerFile(root string, host xferv3.Host) error {
	_, err := xferv3.LoadPeer(root, host)
	if errors.Is(err, xferv3.ErrNoPeer) {
		// The loader also names a half pairing and its repair.
		_, err = xferv3.LoadPairing(root, host)
	}
	return err
}

func loadHostState(root, peerName string) (xferv3.HostState, error) {
	hostID, err := bridge.LoadHostID(root)
	if err != nil {
		return xferv3.HostState{}, err
	}
	local, err := xferv3.ParseHost(hostID)
	if err != nil {
		return xferv3.HostState{}, err
	}
	peerHost, err := xferv3.ParseHost(peerName)
	if err != nil {
		return xferv3.HostState{}, err
	}
	pairing, err := xferv3.LoadPairing(root, peerHost)
	if err != nil {
		return xferv3.HostState{}, err
	}
	key, err := bridge.LoadIdentity(root)
	if err != nil {
		return xferv3.HostState{}, err
	}
	static, err := xferv3.StaticFromSeed(key.Private.Seed())
	if err != nil {
		return xferv3.HostState{}, err
	}
	return xferv3.HostState{
		Root:     root,
		Local:    local,
		LocalKey: key.Private,
		Static:   static,
		Snap: xferv3.Snapshot{
			Local:   local,
			Peer:    pairing.Host,
			PeerKey: pairing.SigningKey,
			AllowIn: pairing.AllowIn,
			X25519:  pairing.X25519,
		},
	}, nil
}
