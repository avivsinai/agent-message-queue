package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/zapworktree"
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
		{"-C", repo, "worktree", "add", "-b", "other", filepath.Join(dir, "gamma")},
	} {
		if out, err := zapTestGit(args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	// Add one commit per worktree so the export carries objects the
	// destination clone does not have.
	dirty := filepath.Join(dir, "delta", "dirty.txt")
	if err := os.WriteFile(dirty, []byte("working bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := zapTestGit("-C", filepath.Join(dir, "delta"), "add", "dirty.txt"); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	if out, err := zapTestGit("-C", filepath.Join(dir, "delta"), "commit", "-qm", "delta work"); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
	// gamma's file stays uncommitted to prove uncommitted edits travel.
	dirty2 := filepath.Join(dir, "gamma", "gamma.txt")
	if err := os.WriteFile(dirty2, []byte("gamma bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(dir, "artifact.tar")
	if code := run([]string{"worktree", "export", "--repo", repo, artifact}); code != 0 {
		t.Fatalf("export exit code = %d, want 0", code)
	}
	// Clone only the base branch with --no-local so the destination has
	// an independent object store that lacks the worktree commits.
	clone := filepath.Join(dir, "clone")
	if out, err := zapTestGit("clone", "-q", "--no-local", "--single-branch", "--branch", "main", repo, clone); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	// Assert the destination does NOT have the worktree HEAD before import.
	deltaHead, err := zapTestGit("-C", filepath.Join(dir, "delta"), "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zapTestGit("-C", clone, "cat-file", "-e", strings.TrimSpace(string(deltaHead))); err == nil {
		t.Fatal("destination already has the delta HEAD; object store is not independent")
	}

	// Install a reference-transaction hook sentinel in the import
	// destination. This hook fires on ref updates (git update-ref), which
	// the import uses to create branches and transaction refs. The
	// core.hooksPath override must neutralize it.
	hookSentinel := filepath.Join(dir, "hook-fired")
	hookDir := filepath.Join(clone, ".git", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hookScript := filepath.Join(hookDir, "reference-transaction")
	if err := os.WriteFile(hookScript, []byte("#!/bin/sh\ntouch "+hookSentinel+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Note: a smudge-filter sentinel via .git/info/attributes is not
	// testable here because the import uses worktree add --no-checkout
	// and read-tree, not checkout. The smudge filter only fires on
	// checkout. The reference-transaction hook above is the provable
	// sentinel: it fires on git update-ref, which the import uses to
	// create branches and transaction refs.

	code := run([]string{"worktree", "import", "--repo", clone, "--worktree", "delta", "--worktree", "gamma", "--at", "delta=placed-delta", "--at", "gamma=placed-gamma", artifact})
	if code != 0 {
		t.Fatalf("import exit code = %d, want 0", code)
	}

	// Verify both worktrees imported.
	raw, err := os.ReadFile(filepath.Join(clone, "placed-delta", "dirty.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "working bytes" {
		t.Fatalf("imported delta dirty bytes = %q", raw)
	}
	raw2, err := os.ReadFile(filepath.Join(clone, "placed-gamma", "gamma.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw2) != "gamma bytes" {
		t.Fatalf("imported gamma bytes = %q", raw2)
	}

	// The reference-transaction hook must not fire: core.hooksPath
	// neutralizes it. Proven red by removing the override in a scratch
	// copy (the hook fires and the test fails).
	if _, err := os.Stat(hookSentinel); err == nil {
		t.Fatal("reference-transaction hook fired during import")
	}
}

// TestZapRunMalformedAtExitsTwo proves a malformed --at is a usage error:
// exit 2, not a typed action refusal on exit 6.
func TestZapRunMalformedAtExitsTwo(t *testing.T) {
	for _, at := range []string{"noseparator", "=path", "id="} {
		code := run([]string{"worktree", "import", "--repo", t.TempDir(), "--at", at, "artifact.tar"})
		if code != 2 {
			t.Fatalf("--at %q: exit code = %d, want 2", at, code)
		}
	}
}

// TestZapRunUnknownAtExitsTwo proves an unknown --at id is a usage error:
// exit 2, not a typed action refusal on exit 6.
func TestZapRunUnknownAtExitsTwo(t *testing.T) {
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
	artifact := filepath.Join(dir, "artifact.tar")
	if code := run([]string{"worktree", "export", "--repo", repo, artifact}); code != 0 {
		t.Fatalf("export exit code = %d, want 0", code)
	}
	clone := filepath.Join(dir, "clone")
	if out, err := zapTestGit("clone", "-q", "--no-local", "--single-branch", "--branch", "main", repo, clone); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	// Select only the delta worktree and pass --at for it plus an unknown id.
	code := run([]string{"worktree", "import", "--repo", clone, "--worktree", "delta", "--at", "delta=placed", "--at", "nonexistent=wt", artifact})
	if code != 2 {
		t.Fatalf("unknown --at exit code = %d, want 2", code)
	}
}

// TestZapVersionFlag proves --version prints the build version and exits 0.
func TestZapVersionFlag(t *testing.T) {
	if code := run([]string{"--version"}); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if !strings.HasPrefix(zapVersionText(), "amq-zap ") {
		t.Fatalf("version text = %q, want prefix %q", zapVersionText(), "amq-zap ")
	}
	if version == "" {
		t.Fatal("version var is empty")
	}
}

// TestZapPrintImportedPrintsActualDestination proves the import summary
// prints each worktree at its actual destination path — the --at placement,
// not the path recorded in the artifact.
func TestZapPrintImportedPrintsActualDestination(t *testing.T) {
	var out strings.Builder
	zapPrintImported(&out, []zapworktree.ZapWorktreeEntry{
		{ID: "delta", Path: "placed", HeadOID: "0123456789abcdef"},
	})
	if got, want := out.String(), "imported placed (head 0123456789)\n"; got != want {
		t.Fatalf("import summary = %q, want %q", got, want)
	}
}

// runPrinted runs a command line and returns its exit code and standard output.
func runPrinted(t *testing.T, args ...string) (int, string) {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	stdout := os.Stdout
	os.Stdout = file
	defer func() { os.Stdout = stdout }()
	code := run(args)
	text, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return code, string(text)
}

func zapTestGit(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestZapUsageTextMentionsBothCommands(t *testing.T) {
	// The usage line is the only CLI documentation some terminals see.
	text := zapUsageText()
	for _, want := range []string{
		"worktree export",
		"worktree import",
		"plan ENV --to HOST [--no-handoff SEAT | --no-handoff session/NAME:SEAT]",
		"push ENV --to HOST [--no-handoff SEAT | --no-handoff session/NAME:SEAT]",
		"pull ENV --from HOST",
		"demo USER@HOST",
		"status --root R [--tx TX]",
		"recover --root R TX",
		"recover --slot ENV TX",
		"abort --root R TX [--settle-local]",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("usage text lacks %q:\n%s", want, text)
		}
	}
}

// Regression: review found malformed USER@HOST values reached SSH option parsing.
func TestDemoHelpAndTargetValidation(t *testing.T) {
	code, text := runPrinted(t, "demo", "--help")
	if code != 0 || !strings.Contains(text, "usage: amq-zap demo USER@HOST") {
		t.Fatalf("demo --help: exit %d: %s", code, text)
	}
	t.Setenv("PATH", "") // Accepted targets must never reach installation or SSH in this test.
	for _, target := range []string{"", "host", "@host", "user@", "user@@host", "user@host@extra", "user@-host", "user@ho\nst", "-oProxyCommand=bad", "user@host extra"} {
		if code := run([]string{"demo", target}); code != 2 {
			t.Errorf("demo target %q: exit %d, want usage", target, code)
		}
	}
}

// Regression: agent-message-queue-e4g4. --help printed one line about --root.
func TestTransferCommandHelpListsOptions(t *testing.T) {
	for command, option := range map[string]string{"plan": "--no-handoff", "push": "--no-handoff", "pull": "--from", "status": "--tx", "recover": "--slot", "abort": "--settle-local"} {
		code, text := runPrinted(t, command, "--help")
		if code != 0 || !strings.Contains(text, "usage: amq-zap "+command) || !strings.Contains(text, "\n  "+option) || !strings.Contains(text, "\n  --json") {
			t.Errorf("%s --help: exit %d:\n%s", command, code, text)
		}
	}
}

// Review found unused slot arguments could execute a command or report a gate refusal.
func TestZapSlotArgumentErrors(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"status", "--root", root, "unexpected"}, {"pause", "--root", root, "--control", root}} {
		if code := run(args); code != 2 {
			t.Errorf("%v: exit %d, want usage", args, code)
		}
	}
}

// Review found hundreds of config subprocesses in one zap transfer.
func TestZapExportBoundsConfigReadsPerCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX Git shim")
	}
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", repo},
		{"-C", repo, "-c", "user.email=test@example.invalid", "-c", "user.name=test", "commit", "-qm", "init", "--allow-empty"},
		{"-C", repo, "worktree", "add", "-b", "side", filepath.Join(dir, "side")},
	} {
		if out, err := zapTestGit(args...); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls")
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	shim := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + quote(log) + "\nexec " + quote(git) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(shim), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, name := range []string{"first", "second"} {
		if code := run([]string{"worktree", "export", "--repo", repo, filepath.Join(dir, name+".tar")}); code != 0 {
			t.Fatalf("export exit %d", code)
		}
		calls, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		global := strings.Count(string(calls), "config --global --get core.excludesFile")
		filters := strings.Count(string(calls), "config --includes --null --name-only --get-regexp")
		// Each checkout gets one metadata lookup and one fresh status lookup.
		if global != 1 || filters != 4 {
			t.Fatalf("export read global config %d times and filter config %d times", global, filters)
		}
		if err := os.Remove(log); err != nil {
			t.Fatal(err)
		}
	}
}
