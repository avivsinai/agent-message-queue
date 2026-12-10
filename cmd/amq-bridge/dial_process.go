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
	ctx, cancel := context.WithTimeout(context.Background(), cfg.Timeout)
	defer cancel()
	args := append([]string(nil), cfg.Argv[1:]...)
	args = append(args, cfg.RemoteBin, "listen", "--root", cfg.RemoteRoot, "--peer", peer, "--stdio", "--timeout", cfg.Timeout.String())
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
	rw := struct {
		io.Reader
		io.Writer
	}{stdout, stdin}
	exchangeErr := syncStdio(root, peer, true, rw, rw)
	_ = stdin.Close()
	_ = stdout.Close()
	waitErr := cmd.Wait()
	<-stderrDone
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
	if l.line != "" {
		return l.line
	}
	return strings.TrimSpace(string(l.partial))
}
