package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A concurrent actor can change the clean checkout after validation's
// final status read. A fast-forward then changes that branch, not the verified
// default. Report the mismatch instead of returning success. No rollback here:
// another actor's switch and AMQ's own completed fast-forward must stay inspectable.
func TestSyncMergedReportsPostValidationBranchSwitch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell executable to interpose one Git invocation")
	}
	root := t.TempDir()
	seed := newWorktreeTestRepo(t, filepath.Join(root, "seed"))
	origin := filepath.Join(root, "origin.git")
	cmd := exec.Command("git", "clone", "--quiet", "--bare", seed.Dir, origin)
	cmd.Env = StableGitEnvironment(os.Environ())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bare origin: %v %s", err, out)
	}
	primary := filepath.Join(root, "primary")
	cmd = exec.Command("git", "clone", "--quiet", "--branch", "main", origin, primary)
	cmd.Env = StableGitEnvironment(os.Environ())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clone: %v %s", err, out)
	}
	shared := seed.At(primary)
	shared.Run(t, "config", "user.name", "Fixture")
	shared.Run(t, "config", "user.email", "fixture@example.invalid")
	shared.Run(t, "branch", "unrelated", "main")
	author := seed.At(filepath.Join(root, "author"))
	cmd = exec.Command("git", "clone", "--quiet", "--branch", "main", origin, author.Dir)
	cmd.Env = StableGitEnvironment(os.Environ())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("author clone: %v %s", err, out)
	}
	author.Run(t, "config", "user.name", "Fixture")
	author.Run(t, "config", "user.email", "fixture@example.invalid")
	if err := os.WriteFile(filepath.Join(author.Dir, "merged.txt"), []byte("merged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	author.Run(t, "add", "merged.txt")
	author.Run(t, "commit", "--quiet", "-m", "merge commit")
	author.Run(t, "push", "--quiet", "origin", "main:main")
	target := author.Run(t, "rev-parse", "HEAD")
	before := shared.Run(t, "rev-parse", "main")

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(root, "wrapper", "git")
	if err := os.MkdirAll(filepath.Dir(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}
	statuses := filepath.Join(root, "status-count")
	if err := os.WriteFile(statuses, []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"case \"$*\" in\n" +
		"  *\" status --porcelain=v1\"*)\n" +
		"    count=$(cat \"" + statuses + "\")\n" +
		"    count=$((count + 1))\n" +
		"    printf \"%s\\n\" \"$count\" >\"" + statuses + "\"\n" +
		"    if [ \"$count\" -eq 2 ]; then\n" +
		"      \"" + realGit + "\" -C \"" + primary + "\" switch --quiet unrelated\n" +
		"    fi;;\n" +
		"esac\n" +
		"exec \"" + realGit + "\" \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(wrapper)+string(os.PathListSeparator)+os.Getenv("PATH"))

	err = SyncMerged(context.Background(), primary, origin, "main", target)
	if err == nil || !strings.Contains(err.Error(), "after fast-forward") || !strings.Contains(err.Error(), "unrelated") {
		t.Fatalf("branch switch was accepted or ambiguously reported: %v", err)
	}
	if shared.Run(t, "rev-parse", "main") != before {
		t.Fatal("the unselected main branch changed")
	}
	if shared.Run(t, "symbolic-ref", "--short", "HEAD") != "unrelated" {
		t.Fatal("the mutation point did not switch the actual checkout")
	}
	if shared.Run(t, "rev-parse", "unrelated") != target {
		t.Fatal("the completed forward was not preserved for reporting")
	}
}
