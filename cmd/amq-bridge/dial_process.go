package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
)

var errDialTimeout = errors.New("bridge dial timed out")

func runDialExchange(root, peer string, cfg bridge.DialConfig) error {
	return runDialExchangeContext(context.Background(), root, peer, cfg)
}

func runDialExchangeContext(parent context.Context, root, peer string, cfg bridge.DialConfig) error {
	ctx, cancel := context.WithTimeout(parent, cfg.Timeout)
	defer cancel()
	localHost, err := bridge.LoadHostID(root)
	if err != nil {
		return err
	}
	args := append([]string(nil), cfg.Argv[1:]...)
	args = append(args, cfg.RemoteBin, "listen", "--root", cfg.RemoteRoot, "--peer", localHost, "--stdio", "--timeout", cfg.Timeout.String())
	cmd := exec.CommandContext(ctx, cfg.Argv[0], args...)
	cmd.Env = append([]string{"PATH=" + cfg.Path}, nonPathEnvironment()...)
	setDialProcessGroup(cmd)
	cmd.WaitDelay = 200 * time.Millisecond
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr := &lastLine{}
	stderrReader, stderrWriter, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd.Stderr = stderrWriter
	stderrDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(stderr, stderrReader)
		_ = stderrReader.Close()
		close(stderrDone)
	}()
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderrWriter.Close()
		_ = stderrReader.Close()
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return commandError{code: 3, err: fmt.Errorf("dial transport missing: %w", err)}
		}
		return fmt.Errorf("start dial transport: %w", err)
	}
	_ = stderrWriter.Close()
	// On unix exec.CommandContext already runs cmd.Cancel (the group
	// SIGKILL) when ctx ends after Start. This goroutine exists for the
	// platforms without process groups (dial_process_other.go): closing the
	// pipes may be the only thing that unblocks the stdio copy, because
	// cmd.Cancel is a no-op there. The ctx-cancellation test fails without
	// it on those platforms and cannot observe the difference on unix.
	cancelDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = killDialProcessGroup(cmd)
			_ = stdin.Close()
			_ = stdout.Close()
		case <-cancelDone:
		}
	}()
	defer close(cancelDone)
	rw := struct {
		io.Reader
		io.Writer
	}{stdout, stdin}
	exchangeErr := syncStdio(root, peer, true, rw, rw)
	_ = stdin.Close()
	_ = stdout.Close()
	// A transport may exit while leaving a descendant with the protocol or
	// stderr pipe. Kill an unsuccessful or expired exchange's group before
	// final waits. A successful direct child is allowed to exit normally.
	var cleanupErr error
	if exchangeErr != nil || ctx.Err() != nil {
		cleanupErr = killDialProcessGroup(cmd)
	}
	waitErr := cmd.Wait()
	select {
	case <-stderrDone:
	case <-time.After(200 * time.Millisecond):
		_ = killDialProcessGroup(cmd)
		_ = stderrReader.Close()
		<-stderrDone
	}
	if cleanupErr != nil && exchangeErr == nil && waitErr == nil {
		return fmt.Errorf("dial descendant cleanup: %w", cleanupErr)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		if line := stderr.String(); line != "" {
			return commandError{code: 4, err: fmt.Errorf("%w: %s", errDialTimeout, line)}
		}
		return commandError{code: 4, err: errDialTimeout}
	}
	if exchangeErr != nil {
		return exchangeErr
	}
	return waitErr
}

func nonPathEnvironment() []string {
	var env []string
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "PATH=") {
			env = append(env, entry)
		}
	}
	return env
}

type lastLine struct {
	mu      sync.Mutex
	partial []byte
	line    string
}

func (l *lastLine) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	data := append(l.partial, p...)
	for {
		newline := bytes.IndexByte(data, '\n')
		if newline < 0 {
			break
		}
		if line := strings.TrimSpace(string(data[:newline])); line != "" {
			l.line = line
		}
		data = data[newline+1:]
	}
	const maxStderrLine = 64 << 10
	if len(data) > maxStderrLine {
		data = data[len(data)-maxStderrLine:]
	}
	l.partial = append(l.partial[:0], data...)
	return len(p), nil
}

func (l *lastLine) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if partial := strings.TrimSpace(string(l.partial)); partial != "" {
		return partial
	}
	return l.line
}

// runBoundedDial runs one remote command without inheriting the caller's
// stdin. Pairing uses this before a peer pin exists; sync still requires one.
func runBoundedDial(cfg bridge.DialConfig, args []string, input io.Reader) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), cfg.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, cfg.Argv[0], args...)
	cmd.Env = append([]string{"PATH=" + cfg.Path}, nonPathEnvironment()...)
	cmd.Stdin = input
	setDialProcessGroup(cmd)
	cmd.WaitDelay = 200 * time.Millisecond
	var stdout boundedOutput
	cmd.Stdout = &stdout
	stderr := &lastLine{}
	stderrReader, stderrWriter, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = stderrWriter
	stderrDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(stderr, stderrReader)
		_ = stderrReader.Close()
		close(stderrDone)
	}()
	if err := cmd.Start(); err != nil {
		_ = stderrWriter.Close()
		_ = stderrReader.Close()
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return nil, commandError{code: 3, err: fmt.Errorf("dial transport missing: %w", err)}
		}
		return nil, fmt.Errorf("start dial transport: %w", err)
	}
	_ = stderrWriter.Close()
	waitResult := make(chan error, 1)
	go func() { waitResult <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-waitResult:
	case <-ctx.Done():
		_ = killDialProcessGroup(cmd)
		waitErr = <-waitResult
	}
	if waitErr != nil {
		_ = killDialProcessGroup(cmd)
	}
	select {
	case <-stderrDone:
	case <-time.After(200 * time.Millisecond):
		_ = killDialProcessGroup(cmd)
		_ = stderrReader.Close()
		<-stderrDone
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		if line := stderr.String(); line != "" {
			return nil, commandError{code: 4, err: fmt.Errorf("%w: %s", errDialTimeout, line)}
		}
		return nil, commandError{code: 4, err: errDialTimeout}
	}
	if waitErr != nil {
		if line := stderr.String(); line != "" {
			return nil, fmt.Errorf("remote command failed: %s: %w", line, waitErr)
		}
		return nil, waitErr
	}
	return stdout.buf.Bytes(), nil
}
