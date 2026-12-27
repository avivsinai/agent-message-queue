package source_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

type discoverRunner struct {
	out []byte
	err error
	dir string
}

func (r discoverRunner) Run(_ context.Context, dir string, argv []string) ([]byte, error) {
	if len(argv) != 5 || argv[0] != "bd" || argv[1] != "--readonly" || argv[3] != "where" {
		return nil, fmt.Errorf("unexpected discovery argv: %v", argv)
	}
	if r.dir != "" && r.dir != dir {
		return nil, fmt.Errorf("wrong dir: %s", dir)
	}
	return r.out, r.err
}

func (r discoverRunner) RunLimited(_ context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(context.Background(), dir, argv)
}

func (discoverRunner) WithInput(_ io.Reader) board.Runner { panic("unused") }

func discoverEnv(run board.Runner) board.Env {
	return board.Env{
		Dir: "/project", Now: time.Now, Run: run,
		LookPath: func(string) (string, error) { return "/bin/bd", nil },
	}
}

// Bead agent-message-queue-8m79: the source no longer invents beads
// discovery; bd's answer covers linked worktrees and project boundaries.
func TestBeadsDiscoverWithoutBeadsHomeIsUnavailable(t *testing.T) {
	if os.Getenv("BEADS_DIR") != "" {
		t.Skip("an inherited BEADS_DIR changes what bd reports")
	}
	env := discoverEnv(discoverRunner{
		out: []byte(`{ "error": "no_beads_directory", "message": "No active beads workspace found." }`),
		err: fmt.Errorf("exit 1"),
	})
	read := func(env board.Env) board.Result {
		return board.Acquire(context.Background(), env, []board.Source{source.Beads{}}, board.DefaultConfig(), "test").Results[0].Result
	}
	// A project without beads is not set up: nothing failed.
	if got := read(env); got.Status != board.StatusUnavailable || !got.HomeAbsent || got.Detail != "no beads home in this project" {
		t.Fatalf("project without beads = %+v, want unavailable and not set up", got)
	}
	// bd gives the same answer for a project whose .beads redirect is broken.
	env.Dir = t.TempDir()
	if err := os.Mkdir(filepath.Join(env.Dir, ".beads"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := read(env); got.Status != board.StatusUnavailable || got.HomeAbsent {
		t.Fatalf("project with a broken .beads = %+v, want unavailable and not absent", got)
	}
}

// A real database answer makes the source available. Its read still owns
// an error reading that database; discovery does not swallow that failure.
func TestBeadsDiscoverWithBeadsHome(t *testing.T) {
	env := discoverEnv(discoverRunner{out: []byte(`{"database_path":"/checkout/.beads/db"}`)})
	if ok, _ := (source.Beads{}).Discover(env); !ok {
		t.Fatal("bd has a database, want available")
	}
}

// The tracker resolves a linked worktree to its checkout's database. This
// used to be found only through a filesystem walk that crossed git roots.
func TestBeadsDiscoverUsesLinkedWorktreeDatabase(t *testing.T) {
	checkout := filepath.Join(t.TempDir(), "checkout")
	worktree := filepath.Join(t.TempDir(), "worktree")
	for _, dir := range []string{checkout, worktree} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(checkout, ".git", "worktrees", "worktree"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: "+filepath.Join(checkout, ".git", "worktrees", "worktree")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(checkout, ".beads"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := discoverEnv(discoverRunner{out: []byte(`{"database_path":"/checkout/.beads/embeddeddolt"}`), dir: worktree})
	if ok, why := (source.Beads{}).Discover(env); !ok {
		t.Fatalf("linked worktree unavailable: %s", why.Detail)
	}
}

// A read error is a real source, not an absent one: the following Read
// returns read_failed instead of silently hiding the failure.
func TestBeadsDiscoverReadFailureRemainsVisible(t *testing.T) {
	env := discoverEnv(discoverRunner{err: fmt.Errorf("database connection failed")})
	if ok, _ := (source.Beads{}).Discover(env); !ok {
		t.Fatal("unknown bd failure swallowed as unavailable")
	}
}
