package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestZapRunRefusesWithExitSix proves the user-visible refusal contract: a
// zap refusal prints one typed line and exits 6, not 1.
func TestZapRunRefusesWithExitSix(t *testing.T) {
	dir := t.TempDir()
	artifact := filepath.Join(dir, "artifact.tar")
	code := run([]string{"worktree", "export", "--repo", dir, artifact})
	if code != 6 {
		t.Fatalf("exit code = %d, want 6", code)
	}
	if _, err := os.Stat(artifact); !os.IsNotExist(err) {
		t.Fatalf("refused export wrote %s", artifact)
	}
}

// TestZapRunBadInvocationExitsTwo proves a usage error exits 2.
func TestZapRunBadInvocationExitsTwo(t *testing.T) {
	if code := run([]string{"worktree"}); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if code := run([]string{"nonsense"}); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
}

// TestZapRunExportImportRoundTrip proves the CLI moves one dirty worktree's
// bytes end to end through the real command surface.
func TestZapRunExportImportRoundTrip(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", repo},
		{"-C", repo, "config", "user.email", "zap@example.invalid"},
		{"-C", repo, "config", "user.name", "zap"},
		{"-C", repo, "commit", "-qm", "init", "--allow-empty"},
		{"-C", repo, "worktree", "add", "-b", "side", filepath.Join(dir, "delta")},
	} {
		if out, err := zapTestGit(args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	dirty := filepath.Join(dir, "delta", "dirty.txt")
	if err := os.WriteFile(dirty, []byte("working bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(dir, "artifact.tar")
	if code := run([]string{"worktree", "export", "--repo", repo, artifact}); code != 0 {
		t.Fatalf("export exit code = %d, want 0", code)
	}
	clone := filepath.Join(dir, "clone")
	if out, err := zapTestGit("clone", "-q", "--no-local", repo, clone); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	code := run([]string{"worktree", "import", "--repo", clone, "--worktree", "delta", "--at", "delta=placed", artifact})
	if code != 0 {
		t.Fatalf("import exit code = %d, want 0", code)
	}
	raw, err := os.ReadFile(filepath.Join(clone, "placed", "dirty.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "working bytes" {
		t.Fatalf("imported dirty bytes = %q", raw)
	}
}

func zapTestGit(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestZapUsageTextMentionsBothCommands(t *testing.T) {
	// The usage line is the only CLI documentation some terminals see.
	text := zapUsageText()
	for _, want := range []string{"worktree export", "worktree import"} {
		if !strings.Contains(text, want) {
			t.Fatalf("usage text lacks %q:\n%s", want, text)
		}
	}
}
