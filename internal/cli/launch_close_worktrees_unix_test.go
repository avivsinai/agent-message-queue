//go:build darwin || linux

package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

// Review #2382: close from a project subdirectory used the subdirectory as
// ProjectRoot and kept every seat worktree as ticket_project_mismatch.
func TestLaunchCloseRemoveWorktreesFromProjectSubdirectory(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, pinned, binding := setupCloseStopSession(t, "collab", "claude", backend)
	project := filepath.Dir(filepath.Dir(root))
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(workspace.StableGitEnvironment(os.Environ()),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, output)
		}
	}
	origin := filepath.Join(t.TempDir(), "origin.git")
	runGit(t.TempDir(), "init", "--bare", "-b", "main", origin)
	runGit(project, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(project, ".gitignore"), []byte(".agent-mail/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(project, "add", ".amqrc", ".amq", ".gitignore")
	runGit(project, "commit", "-m", "project")
	runGit(project, "remote", "add", "origin", origin)
	runGit(project, "push", "-u", "origin", "main")
	runGit(project, "remote", "set-head", "origin", "main")
	worktree := filepath.Join(t.TempDir(), "seat")
	runGit(project, "worktree", "add", "--detach", worktree, "origin/main")
	writeCloseStopTicketAt(t, root, pinned, binding, "claude", launch.ClaudeProvider, deadSeatHolderForTest(t), project, worktree)

	subdirectory := filepath.Join(project, "sub")
	if err := os.Mkdir(subdirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(subdirectory)
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--remove-worktrees", "--dry-run", "--json"})
	})
	var got launch.LayoutCloseResult
	if err != nil || json.Unmarshal([]byte(out), &got) != nil {
		t.Fatalf("close from subdirectory: err=%v out=%q", err, out)
	}
	if got.Outcome != "would_close" || len(got.Worktrees) != 1 || got.Worktrees[0].Outcome != "would_remove" {
		t.Fatalf("close from subdirectory = %+v", got)
	}
}
