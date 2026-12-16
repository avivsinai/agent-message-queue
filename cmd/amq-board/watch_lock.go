package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// startBoardWatchLock takes the board's process-lifetime watch lock before
// the publication is read. os.OpenFile marks the descriptor close-on-exec;
// self-upgrade exec therefore closes the old descriptor and the new image
// takes the lock again during startup.
func startBoardWatchLock(dir string, output io.Writer) (func(), error) {
	path := filepath.Join(dir, "watch.lock")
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
