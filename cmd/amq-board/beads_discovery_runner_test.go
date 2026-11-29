package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

// bd 1.3.4 emits its no-directory payload on stdout with exit 1 and empty
// stderr. The production runner must preserve that payload for Discover.
func TestBeadsDiscoveryReadsStructuredNoHomeError(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("requires POSIX process execution")
	}
	dir := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(executable, filepath.Join(dir, "bd")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AMQ_BOARD_TEST_BD_NO_HOME", "1")
	env := board.Env{
		Dir: dir,
		Run: execRunner{},
		LookPath: func(name string) (string, error) {
			if name == "bd" {
				return filepath.Join(dir, name), nil
			}
			return "", errors.New("not found")
		},
	}
	available, _ := (source.Beads{}).Discover(env)
	if available {
		t.Fatal("Discover enabled beads from a structured no-directory answer")
	}
}
