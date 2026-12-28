package gatefacts

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

func TestDiscoverForCallStopsAfterHungGitProbe(t *testing.T) {
	// Regression for the late hook in CI job 161773250884: probes after a hung
	// Git used all of the discovery time and left too little for the
	// approval-state write.
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX git shim")
	}
	cwd, bin := t.TempDir(), t.TempDir()
	calls := filepath.Join(bin, "calls")
	shim := "#!/bin/sh\necho run >> '" + calls + "'\nexec /bin/sleep 30\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(shim), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	facts, err := DiscoverForCall(context.Background(), gate.Policy{Enabled: true}, gate.Facts{
		Session: "fixture", Harness: "claude", Cwd: cwd, OwnerChannel: "terminal",
		ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"cd ./sub && rm -f ../x"}`),
	}, QueueScope{})
	if err != nil {
		t.Fatal(err)
	}
	runs, err := os.ReadFile(calls)
	if err != nil || string(runs) != "run\n" {
		t.Fatalf("Git runs after a hung probe = %q, %v", runs, err)
	}
	if facts.DirectoryResolutionComplete || facts.ResolvedDirectories != nil {
		t.Fatalf("hung discovery completed directory evidence: %+v", facts)
	}
}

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

func TestResolveDirectoriesHonorsContext(t *testing.T) {
	root := t.TempDir()
	input, _ := json.Marshal(map[string]string{"command": "cd missing && git status"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	facts := ResolveDirectories(ctx, gate.Facts{Cwd: root, OwnerChannel: "terminal", ToolName: "Bash", ToolInput: input, Repository: gate.Repository{Worktree: root}})
	if facts.DirectoryResolutionComplete {
		t.Fatal("canceled directory resolution is complete")
	}
	result, err := gate.Decide(gate.Policy{Enabled: true}, facts)
	if err != nil || result.Decision != gate.Ask {
		t.Fatalf("canceled directory resolution = %+v, %v; want ask", result, err)
	}
}

func TestDiscoverForCallResolvesDirectoryFacts(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	input, _ := json.Marshal(map[string]string{"command": "cd ./sub && rm -f ../x"})
	facts, err := DiscoverForCall(context.Background(), gate.Policy{Enabled: true}, gate.Facts{
		Cwd: root, ToolName: "Bash", ToolInput: input, OwnerChannel: "terminal",
	}, QueueScope{})
	if err != nil {
		t.Fatal(err)
	}
	if !facts.DirectoryResolutionComplete || facts.Repository.ResolvedWorktree == "" {
		t.Fatalf("DiscoverForCall returned incomplete directory facts: %+v", facts)
	}
	result, err := gate.Decide(gate.Policy{Enabled: true}, facts)
	if err != nil || result.Decision != gate.Allow {
		t.Fatalf("resolved inside cd and deletion = %+v, %v; want allow", result, err)
	}
}

type directoryDeadlineContext struct {
	context.Context
	done     chan struct{}
	once     sync.Once
	calls    int
	expireAt int
}

func (c *directoryDeadlineContext) Done() <-chan struct{} { return c.done }

func (c *directoryDeadlineContext) Err() error {
	c.calls++
	if c.expireAt > 0 && c.calls >= c.expireAt {
		c.once.Do(func() { close(c.done) })
		return context.DeadlineExceeded
	}
	return nil
}

func TestDiscoverForCallDropsLateDirectoryEvidence(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	input, _ := json.Marshal(map[string]string{"command": "cd sub && git status"})
	newContext := func(expireAt int) *directoryDeadlineContext {
		return &directoryDeadlineContext{Context: context.Background(), done: make(chan struct{}), expireAt: expireAt}
	}
	control := newContext(0)
	facts, err := DiscoverForCall(control, gate.Policy{Enabled: true}, gate.Facts{
		Cwd: root, OwnerChannel: "terminal", ToolName: "Bash", ToolInput: input,
	}, QueueScope{})
	if err != nil || !facts.DirectoryResolutionComplete {
		t.Fatalf("control directory discovery = %+v, %v", facts, err)
	}
	result, err := gate.Decide(gate.Policy{Enabled: true}, facts)
	if err != nil || result.Decision != gate.Allow {
		t.Fatalf("control directory decision = %+v, %v", result, err)
	}
	t.Logf("control context calls=%d", control.calls)
	late := newContext(control.calls)
	facts, err = DiscoverForCall(late, gate.Policy{Enabled: true}, gate.Facts{
		Cwd: root, OwnerChannel: "terminal", ToolName: "Bash", ToolInput: input,
	}, QueueScope{})
	if err != nil || facts.DirectoryResolutionComplete || len(facts.ResolvedDirectories) != 0 {
		t.Fatalf("late directory discovery = %+v, %v; control calls=%d", facts, err, control.calls)
	}
	result, err = gate.Decide(gate.Policy{Enabled: true}, facts)
	if err != nil || result.Decision != gate.Ask {
		t.Fatalf("late directory decision = %+v, %v", result, err)
	}
}

func TestPlainSymlinkedFolderKeepsMainDeletionBehavior(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	physical := filepath.Join(base, "gx", "plain")
	if err := os.MkdirAll(physical, 0o700); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(base, "gxlink", "plain")
	if err := os.Symlink(filepath.Join(base, "gx"), filepath.Join(base, "gxlink")); err != nil {
		t.Skipf("directory symlink is unavailable: %v", err)
	}
	repository := gate.Repository{Worktree: linked, ResolvedWorktree: physical}
	for _, command := range []string{"rm -f x", "rm -rf build"} {
		t.Run(command, func(t *testing.T) {
			input, _ := json.Marshal(map[string]string{"command": command})
			facts := ResolveDirectories(context.Background(), gate.Facts{Cwd: linked, OwnerChannel: "terminal", ToolName: "Bash", ToolInput: input, Repository: repository})
			result, err := gate.Decide(gate.Policy{Enabled: true}, facts)
			if err != nil || result.Decision != gate.Allow {
				t.Fatalf("plain symlinked folder %q = %+v, %v; want main allow", command, result, err)
			}
		})
	}
}

func TestIncompleteDirectoryEvidenceKeepsOwnerPrompt(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, command, decision string
	}{
		{name: "literal future directory allows", command: "mkdir -p build && cd build && make", decision: gate.Allow},
		{name: "operand cap asks", command: "rm -f" + strings.Repeat(" x", 65), decision: gate.Ask},
	} {
		t.Run(test.name, func(t *testing.T) {
			input, _ := json.Marshal(map[string]string{"command": test.command})
			facts := ResolveDirectories(context.Background(), gate.Facts{Cwd: root, OwnerChannel: "terminal", ToolName: "Bash", ToolInput: input, Repository: gate.Repository{Worktree: root, ResolvedWorktree: root}})
			result, err := gate.Decide(gate.Policy{Enabled: true}, facts)
			if err != nil || result.Decision != test.decision {
				t.Fatalf("decision = %+v, %v; want %s", result, err, test.decision)
			}
		})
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
