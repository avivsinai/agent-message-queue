package commanddial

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
)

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

// Process is one started transport child.
type Process struct {
	cmd          *exec.Cmd
	stderr       *lastLine
	stderrDone   <-chan struct{}
	stderrReader io.Closer
	kill         func() error
	foreground   *foregroundDialTTY
}

// Finish releases the child's pipes after a completed or failed run. A
// foreground holder gives the terminal back to the caller before the pipes
// close, so the next prompt the operator sees is the bridge's own.
func (d *Process) Finish(stdin io.Closer, stdout io.Closer) {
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

// Start starts one transport child. Supervised children lead their
// own process group so a failed exchange can kill descendants that hold the
// protocol or stderr pipes. A foreground child with a controlling terminal
// runs in its own process group made the terminal's foreground group, so
// transport prompts (ssh unknown-host key, password, key passphrase) reach
// the operator's terminal; cancellation kills the whole group. Without a
// terminal the child stays in the caller's foreground group and cancellation
// kills the child itself. input == nil leaves stdin as a pipe the caller
// drives.
func Start(ctx context.Context, cfg Config, args []string, input io.Reader, stdout io.Writer, foreground bool) (*Process, io.WriteCloser, io.ReadCloser, error) {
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
		setProcessGroup(cmd)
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
			return nil, nil, nil, fmt.Errorf("%w: %w", ErrTransportMissing, err)
		}
		return nil, nil, nil, fmt.Errorf("start dial transport: %w", err)
	}
	_ = stderrWriter.Close()
	kill := func() error {
		if foreground && holder.armed {
			return KillGroup(cmd)
		}
		if foreground {
			return killProcess(cmd)
		}
		return KillGroup(cmd)
	}
	return &Process{cmd: cmd, stderr: stderr, stderrDone: stderrDone, stderrReader: stderrReader, kill: kill, foreground: holder}, stdin, stdoutPipe, nil
}

// Wait reaps the child and bounded stderr capture.
func Wait(ctx context.Context, cmd *exec.Cmd, kill func() error, stderrReader io.Closer, stderrDone <-chan struct{}) error {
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

// Command returns the started child for platform-specific exit classification.
func (d *Process) Command() *exec.Cmd { return d.cmd }

// Stderr returns the last bounded diagnostic line captured from the child.
func (d *Process) Stderr() string { return d.stderr.String() }

// Wait reaps the child and bounded stderr capture.
func (d *Process) Wait(ctx context.Context) error {
	return Wait(ctx, d.cmd, d.kill, d.stderrReader, d.stderrDone)
}
