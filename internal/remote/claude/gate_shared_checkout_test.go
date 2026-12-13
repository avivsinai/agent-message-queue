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
		if err := os.WriteFile(filepath.Join(queueRoot, "meta", "config.json"), []byte(`{"version":1,"agents":["user","seat"],"one_way_actions":{"enabled":true}}`), 0o600); err != nil {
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
	t.Setenv("AM_ME", "seat")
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
		{name: "primary", cwd: repo, ask: true},
		{name: "linked", cwd: linked},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			if code := RunGateHook(home, strings.NewReader(gatePayload(test.cwd, "git restore .")), &output); code != 0 {
				t.Fatalf("exit = %d", code)
			}
			if test.ask {
				_, decision, _ := gateResponse(t, output.String())
				if decision != "ask" {
					t.Fatalf("primary response = %q", output.String())
				}
			} else if output.Len() != 0 {
				t.Fatalf("linked response = %q, want ordinary allow", output.String())
			}
		})
	}
}

func runGateGit(t *testing.T, ctx context.Context, dir string, args ...string) {
	t.Helper()
	command := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
}
