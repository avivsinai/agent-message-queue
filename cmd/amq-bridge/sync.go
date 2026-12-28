package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func runSync(args []string) error {
	fs := flag.NewFlagSet("amq-bridge sync", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", os.Getenv(sessionpin.EnvRoot), "local AMQ root")
	peerName := fs.String("peer", "", "peer host")
	all := fs.Bool("all", false, "sync every pinned peer")
	stdio := fs.Bool("stdio", false, "use stdin/stdout as the pipe")
	useLink := fs.Bool("link", false, "open one exchange through the paired link companion")
	dial := fs.Bool("dial", false, "dial the configured transport command")
	timeout := fs.Duration("timeout", 0, "exchange timeout for --dial (configured value) or --link (1m)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*root) == "" {
		return fmt.Errorf("bridge root is required")
	}
	if *useLink {
		if *dial || *stdio {
			return usageError("--link cannot be used with --dial or --stdio")
		}
		return syncLink(*root, *peerName, *all, *timeout)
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
		return usageError("sync needs exactly one of --stdio, --dial or --link")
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
	if err := requirePairing(*root, host); err != nil {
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
			return commandError{code: 3, err: fmt.Errorf("%w for %s; use amq-bridge dial set --help to configure the command", err, *peerName)}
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
	if err := requirePairing(*root, host); err != nil {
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
	sess, err := state.Handshake(rw, initiator)
	if err != nil {
		return err
	}
	return xferv3.Round(sess, state, initiator)
}

// requirePairing refuses a missing or half pairing before a transport starts:
// a dial that fails later reports how its child ended and not this error.
// loadHostState loads the pairing again for the exchange.
func requirePairing(root string, host xferv3.Host) error {
	_, err := xferv3.LoadPairing(root, host)
	return err
}

func loadHostState(root, peerName string) (xferv3.HostState, error) {
	peerHost, err := xferv3.ParseHost(peerName)
	if err != nil {
		return xferv3.HostState{}, err
	}
	pairing, err := xferv3.LoadPairing(root, peerHost)
	if err != nil {
		return xferv3.HostState{}, err
	}
	return xferv3.StateForPairing(root, pairing)
}
