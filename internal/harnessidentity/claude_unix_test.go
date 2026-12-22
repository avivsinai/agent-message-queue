//go:build !windows

package harnessidentity

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Purpose: TestClaudeBindThenLookupReturnsTheIdentity guards that a bound
// Claude session finds its identity again, that rebinding is idempotent, and
// that store files are private. TestClaudeSecondSessionCannotTakeHeldHandle
// guards that one handle has one live Claude session until it releases, and
// that a release leaves a tombstone. TestClaudeRebindingSessionFreesOldHandle
// guards that a session that moves to another handle stops holding the old one.
// TestClaudeHolderWhoseRecordCannotBeReadKeepsHandle is the regression test
// for a pre-merge review finding: a running holder whose record had a bad
// mode lost its handle to the next join, with no notice.

const (
	claudeSessA = "0190a1f0-1111-7000-8000-00000000000a"
	claudeSessB = "0190a1f0-2222-7000-8000-00000000000b"
)

// claudeRunning says every holder still runs, so a held handle is refused.
func claudeRunning(ClaudeRecord) bool { return true }

func claudeRec(home, session, me string) ClaudeRecord {
	root := filepath.Join(home, "q")
	return ClaudeRecord{
		ClaudeSession: session,
		ConfigDir:     filepath.Join(home, ".claude"),
		Identity: Identity{
			Root: root, BaseRoot: root, Me: me,
			RootID: "v1:darwin:1000011:278027", BaseRootID: "v1:darwin:1000011:278027",
		},
	}
}

func TestClaudeBindThenLookupReturnsTheIdentity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	r := claudeRec(home, claudeSessA, "reviewer")
	if _, err := ClaudeBind(r, claudeRunning); err != nil {
		t.Fatal(err)
	}
	if _, err := ClaudeBind(r, claudeRunning); err != nil {
		t.Fatalf("binding the same identity again: %v", err)
	}
	got, err := ClaudeLookup(claudeSessA, r.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Identity != r.Identity || got.ClaudeSession != claudeSessA {
		t.Fatalf("got %+v, want identity %+v", got, r.Identity)
	}
	if _, err := ClaudeLookup(claudeSessB, r.ConfigDir); !errors.Is(err, ErrClaudeNone) {
		t.Fatalf("unknown session: got %v, want ErrClaudeNone", err)
	}
	var files []string
	_ = filepath.Walk(filepath.Join(home, ".amq", "claude-sessions"), func(p string, fi os.FileInfo, _ error) error {
		if fi != nil && fi.Mode().IsRegular() && filepath.Base(p) != ".lock" {
			files = append(files, p)
		}
		return nil
	})
	if len(files) != 2 {
		t.Fatalf("store files %v, want a record and a holder marker", files)
	}
	for _, p := range files {
		if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode %v, want 0600", p, fi.Mode().Perm())
		}
	}
}

func TestClaudeSecondSessionCannotTakeHeldHandle(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	a, b := claudeRec(home, claudeSessA, "reviewer"), claudeRec(home, claudeSessB, "reviewer")
	if _, err := ClaudeBind(a, claudeRunning); err != nil {
		t.Fatal(err)
	}
	var held *ClaudeHeldError
	if _, err := ClaudeBind(b, claudeRunning); !errors.As(err, &held) || held.ClaudeSession != claudeSessA {
		t.Fatalf("got %v, want ClaudeHeldError naming %s", err, claudeSessA)
	}
	if _, err := ClaudeLookup(claudeSessB, b.ConfigDir); !errors.Is(err, ErrClaudeNone) {
		t.Fatalf("refused session left a record: %v", err)
	}
	if _, err := ClaudeLookup(claudeSessA, a.ConfigDir); err != nil {
		t.Fatal(err)
	}
	left, freed, err := ClaudeRelease(claudeSessA, a.ConfigDir)
	if err != nil || !freed || left.Me != "reviewer" || left.Released {
		t.Fatalf("release returned %+v, freed %v, %v", left, freed, err)
	}
	if _, err := ClaudeLookup(claudeSessA, a.ConfigDir); !errors.Is(err, ErrClaudeNone) {
		t.Fatalf("released session: got %v, want ErrClaudeNone", err)
	}
	if _, err := os.Stat(filepath.Join(ClaudeSessionsDir(home), claudeSessA+".json")); err != nil {
		t.Fatalf("tombstone missing: %v", err)
	}
	if _, _, err := ClaudeRelease(claudeSessA, a.ConfigDir); !errors.Is(err, ErrClaudeNone) {
		t.Fatalf("second release: got %v, want ErrClaudeNone", err)
	}
	if _, err := ClaudeBind(b, claudeRunning); err != nil {
		t.Fatal(err)
	}
	if _, err := ClaudeLookup(claudeSessB, b.ConfigDir); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeRebindingSessionFreesOldHandle(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if _, err := ClaudeBind(claudeRec(home, claudeSessA, "reviewer"), claudeRunning); err != nil {
		t.Fatal(err)
	}
	a := claudeRec(home, claudeSessA, "builder")
	if _, err := ClaudeBind(a, claudeRunning); err != nil {
		t.Fatal(err)
	}
	got, err := ClaudeLookup(claudeSessA, a.ConfigDir)
	if err != nil || got.Me != "builder" {
		t.Fatalf("got %+v, %v, want builder", got, err)
	}
	if _, err := ClaudeBind(claudeRec(home, claudeSessB, "reviewer"), claudeRunning); err != nil {
		t.Fatalf("the old handle was not freed: %v", err)
	}
}

func TestClaudeHolderWhoseRecordCannotBeReadKeepsHandle(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	a := claudeRec(home, claudeSessA, "reviewer")
	if _, err := ClaudeBind(a, claudeRunning); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".amq", "claude-sessions", "sessions", claudeSessA+".json")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	var unreadable *ClaudeUnreadableHolderError
	ended := func(ClaudeRecord) bool { return false }
	if _, err := ClaudeBind(claudeRec(home, claudeSessB, "reviewer"), ended); !errors.As(err, &unreadable) || unreadable.Path != path {
		t.Fatalf("ClaudeBind over a holder whose record cannot be read = %v, want an error naming %s", err, path)
	}
	if _, _, err := ClaudeHolder(a.Root, a.RootID, a.Me); !errors.As(err, &unreadable) {
		t.Fatalf("ClaudeHolder = %v, want the unreadable record", err)
	}
}
