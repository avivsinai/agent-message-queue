package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// startBoardWatchLock takes the board's process-lifetime watch lock before
// the publication is read. os.OpenFile marks the descriptor close-on-exec;
// self-upgrade exec therefore closes the old descriptor and the new image
// takes the lock again during startup.
func startBoardWatchLock(dir string, output io.Writer) (func(), error) {
	return startBoardLock(filepath.Join(dir, "watch.lock"), output)
}

func startBoardWatchIntentLock(dir string, output io.Writer) (func(), error) {
	if _, err := os.Lstat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return func() {}, nil
		}
		return nil, err
	}
	requests := filepath.Join(dir, refreshRequestDir)
	if err := os.MkdirAll(requests, 0o700); err != nil {
		return nil, err
	}
	return waitBoardLock(context.Background(), filepath.Join(requests, "watch-wanted.lock"), output, time.Second)
}

func boardWatchWanted(dir string) (bool, error) {
	path := filepath.Join(dir, refreshRequestDir, "watch-wanted.lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	acquired, err := lock.TryLock(file)
	_ = file.Close()
	if err != nil {
		return false, err
	}
	return !acquired, nil
}

func waitBoardWatchLock(ctx context.Context, dir string, output io.Writer) (func(), error) {
	return waitBoardLock(ctx, filepath.Join(dir, "watch.lock"), output, 30*time.Second)
}

func waitBoardLock(ctx context.Context, path string, output io.Writer, wait time.Duration) (func(), error) {
	timeout := time.NewTimer(wait)
	defer timeout.Stop()
	for {
		release, err := startBoardLock(path, io.Discard)
		if !errors.Is(err, errBoardWatcherRunning) {
			return release, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timeout.C:
			return startBoardLock(path, output)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func startBoardLock(path string, output io.Writer) (func(), error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		// Let the publication read report the established missing-board recovery text.
		return func() {}, nil
	}
	if err != nil {
		return nil, err
	}
	acquired, err := lock.TryLock(file)
	if err != nil || !acquired {
		_ = file.Close()
		if err != nil {
			return nil, err
		}
		pid := ""
		if raw, readErr := os.ReadFile(path); readErr == nil {
			if n, parseErr := strconv.Atoi(strings.TrimSpace(string(raw))); parseErr == nil && n > 0 {
				pid = fmt.Sprintf(" (pid %d)", n)
			}
		}
		_, _ = fmt.Fprintf(output, "another board watcher runs on this board%s; stop it first, or use that one\n", pid)
		return nil, errBoardWatcherRunning
	}
	release := func() { _ = file.Close() }
	if err := file.Truncate(0); err != nil {
		release()
		return nil, err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		release()
		return nil, err
	}
	if _, err := fmt.Fprintf(file, "%d\n", os.Getpid()); err != nil {
		release()
		return nil, err
	}
	return release, nil
}
