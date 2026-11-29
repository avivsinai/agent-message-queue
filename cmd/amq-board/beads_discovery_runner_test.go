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
	t.Setenv("PATH", dir)
	program := "#!/bin/sh\nprintf '%s\\n' '{\"error\":\"no_beads_directory\",\"path\":\"/scratch/project\"}'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "bd"), []byte(program), 0700); err != nil {
		t.Fatal(err)
	}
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
