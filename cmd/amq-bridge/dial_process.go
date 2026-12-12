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
	child, stdin, stdout, err := startDialProcess(ctx, cfg, args, nil, nil, false)
	if err != nil {
		return err
	}
	defer child.finish(stdin, stdout)
	cancelDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = killDialProcessGroup(child.cmd)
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
		cleanupErr = killDialProcessGroup(child.cmd)
	}
	waitErr := waitDialProcess(ctx, child.cmd, child.kill, child.stderrReader, child.stderrDone)
	if cleanupErr != nil && exchangeErr == nil && waitErr == nil {
		return fmt.Errorf("dial descendant cleanup: %w", cleanupErr)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		if line := child.stderr.String(); line != "" {
			return commandError{code: 4, err: fmt.Errorf("%w: %s", errDialTimeout, line)}
		}
		return commandError{code: 4, err: errDialTimeout}
	}
	if exchangeErr != nil {
		if mapped, ok := dialChildExitError(waitErr); ok {
			return mapped
		}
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

// dialProcess is one started transport child.
type dialProcess struct {
	cmd          *exec.Cmd
	stderr       *lastLine
	stderrDone   <-chan struct{}
	stderrReader io.Closer
	kill         func() error
	foreground   *foregroundDialTTY
}

// finish releases the child's pipes after a completed or failed run. A
// foreground holder gives the terminal back to the caller before the pipes
// close, so the next prompt the operator sees is the bridge's own.
func (d *dialProcess) finish(stdin io.Closer, stdout io.Closer) {
	if d.foreground != nil {
		d.foreground.restore()
	}
	if stdin != nil {
		_ = stdin.Close()
	}
	if stdout != nil {
		_ = stdout.Close()
	}
	if d.foreground != nil {
		d.foreground.close()
	}
}

// startDialProcess starts one transport child. Supervised children lead their
// own process group so a failed exchange can kill descendants that hold the
// protocol or stderr pipes. A foreground child with a controlling terminal
// runs in its own process group made the terminal's foreground group, so
// transport prompts (ssh unknown-host key, password, key passphrase) reach
// the operator's terminal; cancellation kills the whole group. Without a
// terminal the child stays in the caller's foreground group and cancellation
// kills the child itself. input == nil leaves stdin as a pipe the caller
// drives.
func startDialProcess(ctx context.Context, cfg bridge.DialConfig, args []string, input io.Reader, stdout io.Writer, foreground bool) (*dialProcess, io.WriteCloser, io.ReadCloser, error) {
	cmd := exec.CommandContext(ctx, cfg.Argv[0], args...)
	cmd.Env = append([]string{"PATH=" + cfg.Path}, nonPathEnvironment()...)
	cmd.WaitDelay = 200 * time.Millisecond
	holder := &foregroundDialTTY{}
	if foreground {
		armed, err := prepareForegroundDialTTY()
		if err != nil {
			return nil, nil, nil, err
		}
		holder = armed
		applyForegroundDialProcess(cmd, holder)
	} else {
		setDialProcessGroup(cmd)
	}
	var stdin io.WriteCloser
	if input == nil {
		// No input reader: give the caller the stdin pipe (the exchange
		// drives the protocol through it).
		pipe, err := cmd.StdinPipe()
		if err != nil {
			return nil, nil, nil, err
		}
		stdin = pipe
	} else if reader, ok := input.(*bytes.Reader); ok {
		cmd.Stdin = reader
	} else {
		pipe, err := cmd.StdinPipe()
		if err != nil {
			return nil, nil, nil, err
		}
		stdin = pipe
		go func() {
			_, _ = io.Copy(pipe, input)
			_ = pipe.Close()
		}()
	}
	stderr := &lastLine{}
	stderrReader, stderrWriter, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, err
	}
	cmd.Stderr = stderrWriter
	stderrDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(stderr, stderrReader)
		_ = stderrReader.Close()
		close(stderrDone)
	}()
	var stdoutPipe io.ReadCloser
	if stdout == nil {
		pipe, pipeErr := cmd.StdoutPipe()
		if pipeErr != nil {
			_ = stderrWriter.Close()
			_ = stderrReader.Close()
			return nil, nil, nil, pipeErr
		}
		stdoutPipe = pipe
	} else {
		cmd.Stdout = stdout
	}
	if err := cmd.Start(); err != nil {
		if stdoutPipe != nil {
			_ = stdoutPipe.Close()
		}
		_ = stderrWriter.Close()
		_ = stderrReader.Close()
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil, commandError{code: 3, err: fmt.Errorf("dial transport missing: %w", err)}
		}
		return nil, nil, nil, fmt.Errorf("start dial transport: %w", err)
	}
	_ = stderrWriter.Close()
	kill := func() error {
		if foreground && holder.armed {
			return killDialProcessGroup(cmd)
		}
		if foreground {
			return killDialProcess(cmd)
		}
		return killDialProcessGroup(cmd)
	}
	return &dialProcess{cmd: cmd, stderr: stderr, stderrDone: stderrDone, stderrReader: stderrReader, kill: kill, foreground: holder}, stdin, stdoutPipe, nil
}

// waitDialProcess reaps the child under the context deadline, kills it when
// the deadline passes, and drains stderr.
func waitDialProcess(ctx context.Context, cmd *exec.Cmd, kill func() error, stderrReader io.Closer, stderrDone <-chan struct{}) error {
	waitResult := make(chan error, 1)
	go func() { waitResult <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-waitResult:
	case <-ctx.Done():
		_ = kill()
		waitErr = <-waitResult
	}
	if waitErr != nil {
		_ = kill()
	}
	// A descendant can hold the stderr pipe past the child's death. Close
	// the read end so the copy goroutine finishes and the wait stays
	// bounded by the timeout instead of the holder's lifetime.
	_ = stderrReader.Close()
	select {
	case <-stderrDone:
	case <-time.After(200 * time.Millisecond):
		_ = kill()
		<-stderrDone
	}
	return waitErr
}
