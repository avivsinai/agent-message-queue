package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/commanddial"
)

var errDialTimeout = errors.New("bridge dial timed out")

func runDialExchange(root, peer string, cfg bridge.DialConfig) error {
	return runDialExchangeContext(context.Background(), root, peer, cfg)
}

func runDialExchangeContext(parent context.Context, root, peer string, cfg bridge.DialConfig) error {
	localHost, err := bridge.LoadHostID(root)
	if err != nil {
		return err
	}
	args := append([]string(nil), cfg.Argv[1:]...)
	args = append(args, cfg.RemoteBin, "listen", "--root", cfg.RemoteRoot, "--peer", localHost, "--stdio", "--timeout", cfg.Timeout.String())
	err = commanddial.Exchange(parent, dialConfig(cfg), args, commanddial.Options{TotalTimeout: cfg.Timeout, PreserveChildExit: true}, func(_ context.Context, rw io.ReadWriter) error {
		return syncStdio(root, peer, true, rw, rw)
	})
	if errors.Is(err, commanddial.ErrTransportMissing) {
		return commandError{code: 3, err: err}
	}
	var timeout *commanddial.TimeoutError
	if errors.As(err, &timeout) {
		if timeout.Stderr != "" {
			return commandError{code: 4, err: fmt.Errorf("%w: %s", errDialTimeout, timeout.Stderr)}
		}
		return commandError{code: 4, err: errDialTimeout}
	}
	var dual *commanddial.DualError
	if errors.As(err, &dual) {
		if mapped, ok := dialChildExitError(dual.Child); ok {
			return mapped
		}
		return dual.Protocol
	}
	return err
}

func dialConfig(cfg bridge.DialConfig) commanddial.Config {
	return commanddial.Config{Argv: cfg.Argv, Path: cfg.Path}
}

func startDialProcess(ctx context.Context, cfg bridge.DialConfig, args []string, input io.Reader, stdout io.Writer, foreground bool) (*commanddial.Process, io.WriteCloser, io.ReadCloser, error) {
	child, stdin, stdoutPipe, err := commanddial.Start(ctx, dialConfig(cfg), args, input, stdout, foreground)
	if errors.Is(err, commanddial.ErrTransportMissing) {
		return nil, nil, nil, commandError{code: 3, err: err}
	}
	return child, stdin, stdoutPipe, err
}
