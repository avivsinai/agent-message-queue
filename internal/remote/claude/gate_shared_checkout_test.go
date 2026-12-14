package claude

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
)

func TestGateHookSharedCheckoutPrimaryAsksLinkedAllows(t *testing.T) {
	ctx := context.Background()
	baseDir := t.TempDir()
	repo := filepath.Join(baseDir, "repo")
	linked := filepath.Join(baseDir, "linked")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	runGateGit(t, ctx, repo, "init", "-b", "main")
	runGateGit(t, ctx, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "initial")
	runGateGit(t, ctx, repo, "worktree", "add", "-b", "feature", linked)

	home := filepath.Join(baseDir, "home")
	base := filepath.Join(baseDir, "queue")
	root := filepath.Join(base, "fleet")
	for _, queueRoot := range []string{base, root} {
		if err := fsq.EnsureRootDirs(queueRoot); err != nil {
			t.Fatal(err)
		}
		agents := `"user","seat"`
		if queueRoot == root {
			agents = `"user"` // Only the base declares the non-human seat.
		}
		config := `{"version":1,"agents":[` + agents + `],"one_way_actions":{"enabled":true}}`
		if err := os.WriteFile(filepath.Join(queueRoot, "meta", "config.json"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := fsq.EnsureAgentDirs(queueRoot, "seat"); err != nil {
			t.Fatal(err)
		}
	}
	baseID, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	rootID, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ME", "lead")
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_BASE_ROOT", base)
	t.Setenv("AM_SESSION", "fleet")
	t.Setenv("AM_ROOT_ID", rootID)
	t.Setenv("AM_BASE_ROOT_ID", baseID)

	for _, test := range []struct {
		name string
		cwd  string
		ask  bool
	}{
		{name: "primary with base-only seat", cwd: repo, ask: true},
		{name: "linked with base-only seat", cwd: linked},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			if code := RunGateHook(home, strings.NewReader(gatePayload(test.cwd, "git restore .")), &output); code != 0 {
				t.Fatalf("exit = %d", code)
			}
			if test.ask {
				_, decision, reason := gateResponse(t, output.String())
				if decision != "ask" || !strings.Contains(reason, "checkout=primary") || !strings.Contains(reason, "seats=present") {
					t.Fatalf("primary response = %q", output.String())
				}
			} else if output.Len() != 0 {
				t.Fatalf("linked response = %q, want ordinary allow", output.String())
			}
		})
	}
	t.Run("combined actions retain evidence states", func(t *testing.T) {
		var output bytes.Buffer
		if code := RunGateHook(home, strings.NewReader(gatePayload(repo, "git restore . ; gh pr merge 42")), &output); code != 0 {
			t.Fatalf("exit = %d", code)
		}
		_, decision, reason := gateResponse(t, output.String())
		if decision != "ask" || !strings.Contains(reason, "checkout=primary") || !strings.Contains(reason, "seats=present") {
			t.Fatalf("combined response = %q", output.String())
		}
	})
}

func setupSharedCheckoutApproval(t *testing.T) (repo, home string) {
	t.Helper()
	base := t.TempDir()
	repo = filepath.Join(base, "repo")
	linked := filepath.Join(base, "linked")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, command := range [][]string{{"init", "-b", "main"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "initial"}} {
		runGateGit(t, context.Background(), repo, command...)
	}
	runGateGit(t, context.Background(), repo, "worktree", "add", "-b", "feature", linked)
	home, _ = externalGateFixture(t)
	root := filepath.Join(home, "root")
	files := map[string]string{
		filepath.Join(root, "meta", "config.json"):              `{"version":1,"agents":["user","lead","other"],"one_way_actions":{"enabled":true}}`,
		filepath.Join(root, "agents", "lead", "config.json"):    `{"version":1,"harness":"claude"}`,
		filepath.Join(root, "agents", "lead", "identity.json"):  `{"schema":1,"handle":"lead","harness":"claude","observed_at":"2026-01-01T00:00:00Z","pid":123,"session_id":"session","started_at":"2026-01-01T00:00:00Z"}`,
		filepath.Join(root, "meta", "sessions", "session.json"): `{"name":"session","base_root":"` + root + `","harness":"claude","agent":"lead","pid":123,"started_at":"2026-01-01T00:00:00Z"}`,
	}
	for name, content := range files {
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_BASE_ROOT", root)
	t.Setenv("AM_SESSION", "")
	t.Setenv("AM_ME", "lead")
	identity, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT_ID", identity)
	t.Setenv("AM_BASE_ROOT_ID", identity)
	if err := binding.WriteNamed(binding.Binding{Name: "gate-native", Carrier: binding.CarrierMailbox, Root: root, Handle: "lead", HarnessSession: "fixture-session", BoundAt: "2026-12-10T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	return repo, home
}

func runGateGit(t *testing.T, ctx context.Context, dir string, args ...string) {
	t.Helper()
	command := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "GIT_CONFIG_NOSYSTEM=1"}
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
}
