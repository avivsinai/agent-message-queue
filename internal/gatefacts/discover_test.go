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

func TestDiscoverForCallPreservesInvalidToolInput(t *testing.T) {
	input, _ := json.Marshal(map[string]string{"command": ""})
	policy := gate.Policy{Enabled: true}
	facts := gate.Facts{Cwd: t.TempDir(), ToolName: "Bash", ToolInput: input}
	repository, err := DiscoverForCall(context.Background(), policy, facts)
	if err != nil {
		t.Fatal(err)
	}
	facts.Repository = repository
	result, err := gate.Decide(policy, facts)
	if err != nil || result.Decision != gate.Deny || result.Action != "invalid_tool_input" {
		t.Fatalf("invalid Bash input = %+v, %v", result, err)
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
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "GIT_CONFIG_NOSYSTEM=1"}
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
}
