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
)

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
	baseRoot := filepath.Join(base, ".agent-mail")
	sessionRoot := filepath.Join(baseRoot, "fleet")
	for _, queueRoot := range []string{baseRoot, sessionRoot} {
		if err := fsq.EnsureRootDirs(queueRoot); err != nil {
			t.Fatal(err)
		}
		agents := `"user","lead"`
		if queueRoot == sessionRoot {
			agents = `"user"` // Only the base declares the non-human seat.
		}
		config := `{"version":1,"agents":[` + agents + `],"one_way_actions":{"enabled":true}}`
		if err := os.WriteFile(filepath.Join(queueRoot, "meta", "config.json"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name       string
		cwd        string
		root       string
		decision   string
		policyOnly bool
	}{
		{name: "primary", cwd: repo, root: root, decision: gate.Ask},
		{name: "linked", cwd: linked, root: root, decision: gate.Allow},
		{name: "primary with base-only seat", cwd: repo, root: sessionRoot, decision: gate.Ask},
		{name: "linked with session policy only", cwd: linked, root: sessionRoot, decision: gate.Allow, policyOnly: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.policyOnly {
				path := filepath.Join(sessionRoot, "meta", "config.json")
				original, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(`{"one_way_actions":{"enabled":true}}`), 0o600); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := os.WriteFile(path, original, 0o600); err != nil {
						t.Error(err)
					}
				}()
			}
			var output bytes.Buffer
			args := []string{"--root", test.root, "--owner-channel", "terminal", "--json"}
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
	lateConfig := `{"version":1,"agents":["user","lead","late-seat"],"one_way_actions":{"enabled":true}}`
	if err := os.WriteFile(filepath.Join(baseRoot, "meta", "config.json"), []byte(lateConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(baseRoot, "meta", "config.json"), []byte("{bad json"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, command, decision string
	}{
		{name: "uncovered command skips base roster read", command: "git status", decision: gate.Allow},
		{name: "covered command reads base roster", command: "git restore .", decision: gate.Ask},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			args := []string{"--root", sessionRoot, "--owner-channel", "terminal", "--json"}
			if err := runGateCheck(args, strings.NewReader(gateCall(repo, "Bash", map[string]string{"command": test.command})), &output); err != nil {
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

func TestGateCheckBaseRootDoesNotReadProcessDirectoryRoster(t *testing.T) {
	ctx := t.Context()
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	runGitForGateTest(t, ctx, repo, "init", "-b", "main")
	runGitForGateTest(t, ctx, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "initial")
	root := filepath.Join(base, "queue")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"version":1,"agents":["user"],"one_way_actions":{"enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	processDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(processDir, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(processDir, "meta", "config.json"), []byte(`{"version":1,"agents":["user","lead"],"one_way_actions":{"enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(processDir)
	t.Setenv("HOME", filepath.Join(base, "home"))
	t.Setenv("AM_ROOT", "")
	clearGatePinForTest(t)
	var output bytes.Buffer
	args := []string{"--root", root, "--owner-channel", "terminal", "--json"}
	if err := runGateCheck(args, strings.NewReader(gateCall(repo, "Bash", map[string]string{"command": "git restore ."})), &output); err != nil {
		t.Fatal(err)
	}
	var result gate.Result
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Decision != gate.Allow {
		t.Fatalf("process-directory roster changed decision: %+v", result)
	}
}

func runGitForGateTest(t *testing.T, ctx context.Context, dir string, args ...string) {
	t.Helper()
	command := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "GIT_CONFIG_NOSYSTEM=1"}
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
}
