package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/gatefacts"
)

func TestGateCheckUncoveredCommandSkipsSharedCheckoutResolver(t *testing.T) {
	nativeGatePolicy(t, `{"enabled":true}`)
	original := gateSharedCheckoutResolve
	t.Cleanup(func() { gateSharedCheckoutResolve = original })
	calls := 0
	gateSharedCheckoutResolve = func(_ context.Context, _ string, repository gate.Repository, _ gatefacts.QueueScope) gate.Repository {
		calls++
		return repository
	}
	result := checkGateForTest(t, gateCall(t.TempDir(), "Bash", map[string]string{"command": "git status"}), "terminal")
	if result.Decision != gate.Allow || calls != 0 {
		t.Fatalf("uncovered command = %+v, resolver calls = %d", result, calls)
	}
	nativeGatePolicy(t, `{"enabled":false}`)
	result = checkGateForTest(t, gateCall(t.TempDir(), "Bash", map[string]string{"command": "git restore ."}), "terminal")
	if result.Decision != gate.Allow || calls != 0 {
		t.Fatalf("disabled policy = %+v, resolver calls = %d", result, calls)
	}
}

func TestGateCheckSharedCheckoutPrimaryAsksLinkedAllows(t *testing.T) {
	ctx := t.Context()
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	linked := filepath.Join(base, "linked")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	runGitForGateTest(t, ctx, repo, "init", "-b", "main")
	runGitForGateTest(t, ctx, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "initial")
	runGitForGateTest(t, ctx, repo, "worktree", "add", "-b", "feature", linked)
	root := filepath.Join(base, "queue")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"version":1,"agents":["user","lead"],"one_way_actions":{"enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "lead"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(base, "home"))
	t.Setenv("AM_ROOT", "")
	clearGatePinForTest(t)
	for _, test := range []struct {
		name     string
		cwd      string
		decision string
	}{
		{name: "primary", cwd: repo, decision: gate.Ask},
		{name: "linked", cwd: linked, decision: gate.Allow},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			args := []string{"--root", root, "--owner-channel", "terminal", "--json"}
			if err := runGateCheck(args, strings.NewReader(gateCall(test.cwd, "Bash", map[string]string{"command": "git checkout -- internal/file.go"})), &output); err != nil {
				t.Fatal(err)
			}
			var result gate.Result
			if err := json.Unmarshal(output.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.Decision != test.decision {
				t.Fatalf("decision = %+v, want %s", result, test.decision)
			}
		})
	}
}

func runGitForGateTest(t *testing.T, ctx context.Context, dir string, args ...string) {
	t.Helper()
	command := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
}
