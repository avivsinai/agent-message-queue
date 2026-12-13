package gatefacts

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

func TestDiscoverReadsRepositoryFactsWithoutNetwork(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	runGit(t, ctx, dir, "init", "-b", "feature")
	runGit(t, ctx, dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "initial")
	runGit(t, ctx, dir, "remote", "add", "origin", "https://example.invalid/seat/project.git")
	runGit(t, ctx, dir, "tag", "v1.2.3")
	runGit(t, ctx, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	facts, err := Discover(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	root, _ := filepath.EvalSymlinks(dir)
	if facts.Worktree != root || facts.CurrentBranch != "feature" || facts.Remotes["origin"] != "https://example.invalid/seat/project.git" || facts.DefaultBranches["origin"] != "main" || !facts.Tags["v1.2.3"] || !facts.TagsComplete {
		t.Fatalf("discovered facts = %+v", facts)
	}
	// Repository identity must come from the selected worktree, not an
	// environment override carrying unrelated commits and remote metadata.
	other := t.TempDir()
	runGit(t, ctx, other, "init", "-b", "feature")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	again, err := Discover(ctx, dir)
	if err != nil || !reflect.DeepEqual(facts, again) {
		t.Fatalf("environment changed repository facts: before=%+v after=%+v err=%v", facts, again, err)
	}
}

func TestDirectoryChangeThroughSymlinkAsks(t *testing.T) {
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	primary := filepath.Join(base, "primary")
	linked := filepath.Join(base, "linked")
	if err := os.Mkdir(primary, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit(t, ctx, primary, "init", "-b", "main")
	runGit(t, ctx, primary, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "initial")
	runGit(t, ctx, primary, "worktree", "add", "-b", "feature", linked)
	if err := os.Symlink(primary, filepath.Join(linked, "primary-link")); err != nil {
		t.Skipf("directory symlink is unavailable: %v", err)
	}
	repository, err := Discover(ctx, linked)
	if err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(map[string]string{"command": "cd primary-link && git status"})
	if err != nil {
		t.Fatal(err)
	}
	facts := ResolveDirectories(gate.Facts{Cwd: linked, OwnerChannel: "terminal", ToolName: "Bash", ToolInput: input, Repository: repository})
	operand := filepath.Join(linked, "primary-link")
	resolved, err := filepath.EvalSymlinks(primary)
	if err != nil {
		t.Fatal(err)
	}
	if facts.ResolvedDirectories[operand] != resolved {
		t.Fatalf("resolved directory = %q, want %q", facts.ResolvedDirectories[operand], resolved)
	}
	result, err := gate.Decide(gate.Policy{Enabled: true}, facts)
	if err != nil || result.Decision != gate.Ask || result.Action != "unverified_shell" {
		t.Fatalf("symlinked directory change = %+v, %v; want unverified-shell ask", result, err)
	}
}

func TestDiscoverRequiresAbsoluteWorkingDirectory(t *testing.T) {
	_, err := Discover(context.Background(), "relative")
	if err == nil {
		t.Fatal("relative working directory was accepted")
	}
}

func runGit(t *testing.T, ctx context.Context, dir string, args ...string) {
	t.Helper()
	command := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
}
