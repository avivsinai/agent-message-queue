package gatefacts

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

func TestDiscoverClassifiesConfiguredPushDestinations(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[url \"https://example.invalid/rewritten/\"]\n\tpushInsteadOf = https://example.invalid/alias/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		configure  []string
		owned      []string
		command    string
		wantAction string
		wantRemote string
	}{
		{
			name: "upstream explicit ref selects the protected branch",
			configure: []string{
				"config branch.feature.remote origin",
				"config branch.feature.merge refs/heads/main",
				"config push.default upstream",
			},
			command: "git push --repo=origin main", wantAction: "protected_branch_push",
		},
		{
			name: "push URL replaces fetch ownership",
			configure: []string{
				"config remote.origin.pushurl https://example.invalid/other/project.git",
			},
			command: "git push origin feature", wantAction: "push_non_owned_remote",
		},
		{
			name: "literal URL cannot bypass a push rewrite",
			configure: []string{
				"config url.https://example.invalid/other/.pushInsteadOf https://example.invalid/seat/",
			},
			owned:   []string{"https://example.invalid/seat/project.git"},
			command: "git push https://example.invalid/seat/project.git feature", wantAction: "push_non_owned_remote",
		},
		{
			name: "global push URL rewrite permits its actual owned destination",
			configure: []string{
				"remote set-url origin https://example.invalid/alias/project.git",
			},
			owned:   []string{"https://example.invalid/rewritten/project.git"},
			command: "git push origin feature",
		},
		{
			name: "global push URL rewrite cannot retain source ownership",
			configure: []string{
				"remote set-url origin https://example.invalid/alias/project.git",
			},
			owned:   []string{"https://example.invalid/alias/project.git"},
			command: "git push origin feature", wantAction: "push_non_owned_remote",
		},
		{
			name: "multiple push destinations must all be owned",
			configure: []string{
				"config remote.origin.pushurl https://example.invalid/owned/project.git",
				"config --add remote.origin.pushurl https://example.invalid/other/project.git",
			},
			owned:   []string{"https://example.invalid/owned/project.git"},
			command: "git push origin feature", wantAction: "push_non_owned_remote",
		},
		{
			name: "push URL rewrite cannot retain source ownership",
			configure: []string{
				"config url.https://example.invalid/other/.pushInsteadOf https://example.invalid/seat/",
			},
			owned:   []string{"https://example.invalid/seat/project.git"},
			command: "git push origin feature", wantAction: "push_non_owned_remote",
		},
		{
			name: "multiple owned push destinations can pass",
			configure: []string{
				"config remote.origin.pushurl https://example.invalid/owned/project.git",
				"config --add remote.origin.pushurl https://example.invalid/second/project.git",
			},
			owned:   []string{"https://example.invalid/owned/project.git", "https://example.invalid/second/project.git"},
			command: "git push origin feature",
		},
		{
			name: "pushDefault selects its own remote",
			configure: []string{
				"config branch.feature.remote origin",
				"config branch.feature.merge refs/heads/main",
				"remote add upstream https://example.invalid/upstream/project.git",
				"symbolic-ref refs/remotes/upstream/HEAD refs/remotes/upstream/main",
				"config remote.pushDefault upstream",
				"config push.default current",
			},
			owned:      []string{"https://example.invalid/upstream/project.git"},
			command:    "git push",
			wantRemote: "upstream",
		},
		{
			name: "explicit remote without refspec never inherits tracked origin",
			configure: []string{
				"remote add upstream https://example.invalid/seat/upstream.git",
				"config branch.feature.remote origin",
				"config branch.feature.merge refs/heads/feature",
			},
			owned:   []string{"https://example.invalid/seat/project.git", "https://example.invalid/seat/upstream.git"},
			command: "git push upstream", wantAction: "push_unverified_branch", wantRemote: "origin",
		},
		{
			name: "explicit URL without refspec never inherits tracked origin",
			configure: []string{
				"config branch.feature.remote origin",
				"config branch.feature.merge refs/heads/feature",
			},
			owned:   []string{"https://example.invalid/seat/project.git"},
			command: "git push https://example.invalid/other/project.git", wantAction: "push_unverified_branch", wantRemote: "origin",
		},
		{
			name: "configured refspec is not an ordinary current-branch push",
			configure: []string{
				"config remote.origin.push refs/heads/feature:refs/heads/main",
			},
			command: "git push", wantAction: "destructive_or_unverified_push",
		},
		{
			name: "configured refspec maps an explicit source ref",
			configure: []string{
				"config remote.origin.push refs/heads/feature:refs/heads/main",
			},
			command: "git push origin feature", wantAction: "destructive_or_unverified_push",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			runGit(t, ctx, dir, "init", "-b", "feature")
			runGit(t, ctx, dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "initial")
			runGit(t, ctx, dir, "remote", "add", "origin", "https://example.invalid/seat/project.git")
			runGit(t, ctx, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
			runGit(t, ctx, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
			for _, line := range tc.configure {
				runGit(t, ctx, dir, strings.Fields(line)...)
			}
			input, _ := json.Marshal(map[string]string{"command": tc.command})
			policy := gate.Policy{Enabled: true, OwnedPushURLs: tc.owned}
			facts := gate.Facts{
				Session: "fixture", Harness: "claude", Cwd: dir, OwnerChannel: "terminal",
				ToolName: "Bash", ToolInput: input,
			}
			facts, err := DiscoverForCall(ctx, policy, facts, QueueScope{})
			if err != nil {
				t.Fatal(err)
			}
			repository := facts.Repository
			if tc.wantRemote != "" && repository.PushTarget.Remote != tc.wantRemote {
				t.Fatalf("resolved remote = %q, want %q", repository.PushTarget.Remote, tc.wantRemote)
			}
			result, err := gate.Decide(policy, facts)
			if tc.wantAction == "" {
				if err != nil || result.Decision != gate.Allow {
					t.Fatalf("Decide() = %+v, %v; want allow", result, err)
				}
				return
			}
			if err != nil || result.Decision != gate.Ask || !strings.Contains(result.Action, tc.wantAction) {
				t.Fatalf("Decide() = %+v, %v; want ask containing %q", result, err, tc.wantAction)
			}
		})
	}
}

func TestDiscoverForCallLazilyChecksPushBranchClaims(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX git shim")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, other, detached := filepath.Join(base, "repo"), filepath.Join(base, "other"), filepath.Join(base, "detached")
	runGit(t, ctx, base, "init", "-b", "feature", repo)
	runGit(t, ctx, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "initial")
	runGit(t, ctx, repo, "remote", "add", "origin", "https://example.invalid/seat/project.git")
	runGit(t, ctx, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	runGit(t, ctx, repo, "worktree", "add", "-b", "claimed", other)
	runGit(t, ctx, repo, "worktree", "add", "--detach", detached)
	runGit(t, ctx, repo, "config", "branch.feature.remote", "origin")
	runGit(t, ctx, repo, "config", "branch.feature.merge", "refs/heads/claimed")
	runGit(t, ctx, repo, "config", "push.default", "upstream")

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	logPath := filepath.Join(base, "git-calls.log")
	shimDir := filepath.Join(base, "shim")
	if err := os.Mkdir(shimDir, 0o700); err != nil {
		t.Fatal(err)
	}
	shim := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %s
case " $* " in
*" worktree list "*)
  if [ "${AMQ_TEST_FAIL_WORKTREE_LIST:-}" = 1 ]; then exit 1; fi
  if [ "${AMQ_TEST_BAD_WORKTREE_LIST:-}" = 1 ]; then printf 'garbage\000'; exit 0; fi
  ;;
esac
exec %s "$@"
`, quote(logPath), quote(realGit))
	if err := os.WriteFile(filepath.Join(shimDir, "git"), []byte(shim), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	policy := gate.Policy{Enabled: true}
	decide := func(command string, repository gate.Repository) gate.Result {
		t.Helper()
		input, _ := json.Marshal(map[string]string{"command": command})
		result, err := gate.Decide(policy, gate.Facts{Session: "fixture", Harness: "claude", Cwd: repo, OwnerChannel: "terminal", ToolName: "Bash", ToolInput: input, Repository: repository})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	call := func(command string) (gate.Repository, gate.Result) {
		t.Helper()
		if err := os.WriteFile(logPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		input, _ := json.Marshal(map[string]string{"command": command})
		facts := gate.Facts{Session: "fixture", Harness: "claude", Cwd: repo, OwnerChannel: "terminal", ToolName: "Bash", ToolInput: input}
		facts, err := DiscoverForCall(ctx, policy, facts, QueueScope{})
		if err != nil {
			t.Fatal(err)
		}
		return facts.Repository, decide(command, facts.Repository)
	}
	worktreeCalls := func() int {
		t.Helper()
		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(data), "worktree list")
	}

	repository, result := call("gh pr merge 42")
	if worktreeCalls() != 0 || repository.BranchWorktreesComplete || result.Action != "pr_merge" {
		t.Fatalf("non-push discovery = calls %d, complete %t, result %+v", worktreeCalls(), repository.BranchWorktreesComplete, result)
	}
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	claims, complete := workspace.DiscoverBranchWorktrees(ctx, repo)
	if data, err := os.ReadFile(logPath); err != nil || strings.Count(string(data), "\n") != 1 || !complete || !slices.Equal(claims["claimed"], []string{other}) {
		t.Fatalf("direct claim discovery = calls %q, complete %t, claims %+v, err %v", data, complete, claims, err)
	}
	repository, result = call("git push origin HEAD:refs/heads/claimed")
	if worktreeCalls() != 1 || !repository.BranchWorktreesComplete || !slices.Equal(repository.BranchWorktrees["claimed"], []string{other}) || len(repository.BranchWorktrees) != 1 {
		t.Fatalf("push discovery = calls %d, facts %+v", worktreeCalls(), repository)
	}
	if result.Decision != gate.Ask || !strings.Contains(result.Action, "branch_checked_out_elsewhere") || !strings.Contains(result.Reason, other) || strings.Contains(result.Target, other) {
		t.Fatalf("explicit-ref push = %+v", result)
	}
	result = decide("git push", repository)
	if worktreeCalls() != 1 || result.Decision != gate.Ask || !strings.Contains(result.Action, "branch_checked_out_elsewhere") {
		t.Fatalf("configured bare push = %+v", result)
	}
	result = decide("git push origin HEAD:refs/heads/feature", repository)
	if result.Decision != gate.Allow {
		t.Fatalf("current worktree branch = %+v; want allow", result)
	}
	result = decide("git push origin HEAD:refs/heads/free", repository)
	if result.Decision != gate.Allow {
		t.Fatalf("unclaimed branch = %+v; want allow", result)
	}
	t.Setenv("AMQ_TEST_FAIL_WORKTREE_LIST", "1")
	repository, result = call("git push origin HEAD:refs/heads/claimed")
	if worktreeCalls() != 1 || repository.BranchWorktreesComplete || result.Decision != gate.Ask || !strings.Contains(result.Action, "branch_ownership_unverified") {
		t.Fatalf("read failure = calls %d, complete %t, result %+v", worktreeCalls(), repository.BranchWorktreesComplete, result)
	}
	t.Setenv("AMQ_TEST_FAIL_WORKTREE_LIST", "")
	t.Setenv("AMQ_TEST_BAD_WORKTREE_LIST", "1")
	repository.BranchWorktrees, repository.BranchWorktreesComplete = workspace.DiscoverBranchWorktrees(ctx, repo)
	result = decide("git push origin HEAD:refs/heads/claimed", repository)
	if repository.BranchWorktreesComplete || result.Decision != gate.Ask || !strings.Contains(result.Action, "branch_ownership_unverified") {
		t.Fatalf("malformed registry = complete %t, result %+v", repository.BranchWorktreesComplete, result)
	}
}
