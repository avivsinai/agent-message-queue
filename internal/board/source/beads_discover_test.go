package source_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

// Bead agent-message-queue-8m79. On main the beads source ran every read
// when bd was on PATH, so a project with no beads home failed with
// source_failed even though its docs promised the github shape: shown as
// unavailable, no floor problem. The discover must gate on a beads home.
func TestBeadsDiscoverWithoutBeadsHomeIsUnavailable(t *testing.T) {
	if os.Getenv("BEADS_DIR") != "" {
		t.Skip("BEADS_DIR is set in this test environment; the no-home path would not fire")
	}
	tmp := t.TempDir()
	env := board.Env{
		Dir:      tmp,
		Now:      func() (t2 time.Time) { return time.Now() },
		LookPath: func(string) (string, error) { return "/bin/bd", nil },
		IsDir: func(p string) bool {
			info, err := os.Stat(p)
			return err == nil && info.IsDir()
		},
	}
	ok, detail := (source.Beads{}).Discover(env)
	if ok {
		t.Fatalf("Discover ok = true in a project with no .beads dir; expected unavailable")
	}
	if detail != "no beads home in this project" {
		t.Fatalf("detail = %q, want the documented no-home message", detail)
	}
}

// With a .beads directory at the project root the beads source is available
// exactly as before.
func TestBeadsDiscoverWithBeadsHome(t *testing.T) {
	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, ".beads"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := board.Env{
		Dir:      tmp,
		Now:      func() (t2 time.Time) { return time.Now() },
		LookPath: func(string) (string, error) { return "/bin/bd", nil },
		IsDir: func(p string) bool {
			info, err := os.Stat(p)
			return err == nil && info.IsDir()
		},
	}
	ok, _ := (source.Beads{}).Discover(env)
	if !ok {
		t.Fatal("Discover ok = false even though .beads exists at the project root")
	}
}
