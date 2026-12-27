package source_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

type discoverRunner struct {
	out []byte
	err error
	dir string
	git []string // the worktrees git lists; empty: the project is in no repository
}

func (r discoverRunner) Run(_ context.Context, dir string, argv []string) ([]byte, error) {
	if argv[0] == "git" {
		if len(r.git) == 0 {
			return nil, errors.New("git: fatal: not a git repository (or any of the parent directories): .git")
		}
		return []byte("worktree " + strings.Join(r.git, "\x00\x00worktree ") + "\x00\x00"), nil
	}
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
// A project without beads is not set up: nothing failed. bd gives the same
// answer when a home that the project names is broken, and review of bead
// agent-message-queue-olnb found that hidden below the project's top folder
// and in a linked worktree, and a submodule blamed for its outer project's home.
func TestBeadsDiscoverWithoutBeadsHomeIsUnavailable(t *testing.T) {
	t.Setenv("BEADS_DIR", "")
	for _, test := range []struct {
		name, dir, broken string
		noBD, noGit       bool
		submodule         bool // main/sub is a submodule of main
		absent            bool
	}{
		{name: "no beads", dir: "main", absent: true},
		{name: "no beads and no bd", dir: "main", noBD: true, absent: true},
		{name: "broken home", dir: "main", broken: "main"},
		{name: "broken home and no bd", dir: "main", broken: "main", noBD: true},
		{name: "broken home above a subfolder", dir: "main/sub", broken: "main"},
		{name: "broken home above a subfolder outside git", dir: "main/sub", broken: "main", noGit: true},
		{name: "broken home of a linked worktree", dir: "linked", broken: "main"},
		{name: "bd state in the user's home folder", dir: "main/sub", broken: ".", noGit: true, absent: true},
		{name: "home of an unrelated folder above", dir: "main/sub", broken: ".", absent: true},
		{name: "broken home of the project around a submodule", dir: "main/sub", broken: "main", submodule: true, absent: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("HOME", root)
			t.Setenv("USERPROFILE", root)
			dirs, listed := []string{"main/sub", "linked"}, []string{filepath.Join(root, "main"), filepath.Join(root, "linked")}
			if !test.noGit {
				dirs = append(dirs, "main/.git", "linked/.git")
			}
			if test.submodule {
				dirs = append(dirs, "main/sub/.git")
				listed = []string{filepath.Join(root, "main/.git/modules/sub")}
			}
			for _, dir := range dirs {
				if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if test.broken != "" {
				if err := os.Mkdir(filepath.Join(root, test.broken, ".beads"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			run := discoverRunner{
				out: []byte(`{ "error": "no_beads_directory", "message": "No active beads workspace found." }`),
				err: fmt.Errorf("exit 1"),
			}
			if !test.noGit {
				run.git = listed
			}
			env := discoverEnv(run)
			env.Dir = filepath.Join(root, test.dir)
			detail := "no beads home in this project"
			if test.noBD {
				detail = "bd not on PATH"
				env.LookPath = func(string) (string, error) { return "", os.ErrNotExist }
			}
			got := board.Acquire(context.Background(), env, []board.Source{source.Beads{}}, board.DefaultConfig(), "test").Results[0].Result
			if got.Status != board.StatusUnavailable || got.HomeAbsent != test.absent || got.Detail != detail {
				t.Fatalf("beads source = %+v, want unavailable with %q and absent %v", got, detail, test.absent)
			}
		})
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
