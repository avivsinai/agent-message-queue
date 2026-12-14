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
	if got := facts.ResolvedDirectories[operand]; got.Logical != resolved || got.Physical != resolved {
		t.Fatalf("resolved directory = %+v, want logical and physical %q", got, resolved)
	}
	result, err := gate.Decide(gate.Policy{Enabled: true}, facts)
	if err != nil || result.Decision != gate.Ask || result.Action != "unverified_shell" {
		t.Fatalf("symlinked directory change = %+v, %v; want unverified-shell ask", result, err)
	}
	if err := os.Mkdir(filepath.Join(linked, "inside"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{"a", "b"} {
		if err := os.Mkdir(filepath.Join(linked, directory), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(primary, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		filepath.Join(linked, "a", "b"): primary,
		filepath.Join(linked, "up"):     base,
		filepath.Join(linked, "ps"):     filepath.Join(primary, "sub"),
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name, command, decision, action string
	}{
		{name: "builtin wrapper", command: "builtin cd primary-link && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "later relative cd", command: "cd inside && cd .. && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "later relative same name", command: "cd inside && cd inside && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "bare cd", command: "cd && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "CDPATH", command: "CDPATH=/tmp cd inside && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "deletion through linked parent", command: "rm -rf primary-link/x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "deletion through trailing slash", command: "rm -rf primary-link/", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "deletion through relative trailing slash", command: "rm -rf ./primary-link/", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "deletion through nested trailing slash", command: "rm -rf a/b/", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "deletion through parent trailing slash", command: "rm -rf up/", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "physical parent with unclean path", command: "rm -rf ps/../x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "conflicting resolution stays closed", command: "rm -f a ps/../x b", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "failed resolution stays closed", command: "rm -f missing/../x y", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "relative deletion after cd", command: "cd a && rm -rf b/x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "earlier deletion does not hide later cd", command: "rm -f b/y; cd a && rm -rf b/x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "git deletion through linked parent", command: "git rm -- primary-link/x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "double dash inside", command: "cd -- inside && git status", decision: gate.Allow},
		{name: "physical flag inside", command: "cd -P inside && git status", decision: gate.Allow},
		{name: "logical flag inside", command: "cd -L inside && git status", decision: gate.Allow},
		{name: "double dash outside", command: "cd -- primary-link && git status", decision: gate.Ask, action: "unverified_shell"},
	} {
		t.Run(test.name, func(t *testing.T) {
			input, _ := json.Marshal(map[string]string{"command": test.command})
			facts := ResolveDirectories(gate.Facts{Cwd: linked, OwnerChannel: "terminal", ToolName: "Bash", ToolInput: input, Repository: repository})
			result, err := gate.Decide(gate.Policy{Enabled: true}, facts)
			if err != nil || result.Decision != test.decision || result.Action != test.action {
				t.Fatalf("%s = %+v, %v; want %s %s", test.command, result, err, test.decision, test.action)
			}
		})
	}

	input, _ = json.Marshal(map[string]string{"path": "primary-link/"})
	facts = ResolveDirectories(gate.Facts{Cwd: linked, OwnerChannel: "terminal", ToolName: "Delete", ToolInput: input, Repository: repository})
	result, err = gate.Decide(gate.Policy{Enabled: true}, facts)
	if err != nil || result.Decision != gate.Ask || result.Action != "file_delete_outside_worktree" {
		t.Fatalf("Delete tool through trailing slash = %+v, %v; want ask", result, err)
	}

	if err := os.MkdirAll(filepath.Join(primary, "a", "b", "c"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(primary, "a", "b", "c"), filepath.Join(primary, "logical")); err != nil {
		t.Fatal(err)
	}
	primaryRepository, err := Discover(ctx, primary)
	if err != nil {
		t.Fatal(err)
	}
	input, _ = json.Marshal(map[string]string{"command": "cd logical/../.. && git status"})
	facts = ResolveDirectories(gate.Facts{Cwd: primary, OwnerChannel: "terminal", ToolName: "Bash", ToolInput: input, Repository: primaryRepository})
	entry := facts.ResolvedDirectories[base]
	if entry.Logical != base || entry.Physical != filepath.Join(primary, "a") {
		t.Fatalf("logical/physical resolution = %+v", entry)
	}
	result, err = gate.Decide(gate.Policy{Enabled: true}, facts)
	if err != nil || result.Decision != gate.Ask || result.Action != "unverified_shell" {
		t.Fatalf("logical directory escape = %+v, %v; want ask", result, err)
	}
}

func TestDiscoverForCallPreservesInvalidToolInput(t *testing.T) {
	input, _ := json.Marshal(map[string]string{"command": ""})
	policy := gate.Policy{Enabled: true}
	facts := gate.Facts{Cwd: t.TempDir(), ToolName: "Bash", ToolInput: input}
	facts, err := DiscoverForCall(context.Background(), policy, facts, QueueScope{})
	if err != nil {
		t.Fatal(err)
	}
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
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
}
