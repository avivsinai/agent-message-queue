package launch

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

func TestCloseLayoutRemoveWorktreesRealGit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX Git fixture")
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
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
	origin := filepath.Join(tmp, "origin.git")
	repo := filepath.Join(tmp, "repo")
	runGit(tmp, "init", "--bare", "-b", "main", origin)
	runGit(tmp, "clone", origin, repo)
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "add", "README.md")
	runGit(repo, "commit", "-m", "base")
	runGit(repo, "push", "-u", "origin", "main")
	runGit(repo, "remote", "set-head", "origin", "main")

	safe := filepath.Join(tmp, "merged seat ")
	dirty := filepath.Join(tmp, "dirty-seat")
	unrelated := filepath.Join(tmp, "unrelated-seat")
	for _, path := range []string{safe, dirty, unrelated} {
		runGit(repo, "worktree", "add", "--detach", path, "origin/main")
	}
	if err := os.WriteFile(filepath.Join(dirty, "untracked.txt"), []byte("keep me\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	req := newVacantRexCloseRequest(t)
	seedCloseWorktreeTicket(t, req, "claude", repo, safe)
	seedCloseWorktreeTicket(t, req, "codex", repo, dirty)
	enableCloseWorktrees(&req, repo)
	got := CloseLayout(req)
	if got.ExitCode != 0 || got.Outcome != "closed" {
		t.Fatalf("close = %+v", got)
	}
	if _, err := os.Stat(safe); !os.IsNotExist(err) {
		t.Fatalf("merged worktree with spaces remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dirty, "untracked.txt")); err != nil {
		t.Fatalf("dirty worktree lost data: %v", err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("unrelated worktree was removed: %v", err)
	}
	assertCloseWorktree(t, got, safe, "removed", "")
	assertCloseWorktree(t, got, dirty, "kept", "dirty_or_untracked")
	if len(got.Worktrees) != 2 {
		t.Fatalf("worktree report includes unrelated paths: %+v", got.Worktrees)
	}
}

func TestCloseLayoutRemoveWorktreesDryRun(t *testing.T) {
	req := newVacantRexCloseRequest(t)
	project := closeWorktreeTempDir(t)
	path := filepath.Join(project, "seat")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	seedCloseWorktreeTicket(t, req, "claude", project, path)
	req.DryRun = true
	enableCloseWorktrees(&req, project)
	req.AuditWorktrees = func(context.Context, string) (workspace.WorktreeAudit, error) {
		return workspace.WorktreeAudit{RepoRoot: project, Worktrees: []workspace.WorktreeAuditEntry{{Path: path, Merged: true}}}, nil
	}
	removeCalls := 0
	req.RemoveWorktree = func(context.Context, string, workspace.WorktreeAuditEntry) (string, error) {
		removeCalls++
		return "", nil
	}
	got := CloseLayout(req)
	if got.ExitCode != 0 || got.Outcome != "would_close" || removeCalls != 0 {
		t.Fatalf("dry run = %+v, remove calls = %d", got, removeCalls)
	}
	assertCloseWorktree(t, got, path, "would_remove", "")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("dry run removed the worktree: %v", err)
	}
}

func TestCloseLayoutWorktreeFailureDoesNotStopCloseOrOtherRemovals(t *testing.T) {
	req := newVacantRexCloseRequest(t)
	project := closeWorktreeTempDir(t)
	first := filepath.Join(project, "first")
	second := filepath.Join(project, "second")
	for _, path := range []string{first, second} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	seedCloseWorktreeTicket(t, req, "claude", project, first)
	seedCloseWorktreeTicket(t, req, "codex", project, second)
	enableCloseWorktrees(&req, project)
	req.AuditWorktrees = func(context.Context, string) (workspace.WorktreeAudit, error) {
		return workspace.WorktreeAudit{RepoRoot: project, Worktrees: []workspace.WorktreeAuditEntry{
			{Path: first, Merged: true}, {Path: second, Merged: true},
		}}, nil
	}
	var removed []string
	req.RemoveWorktree = func(_ context.Context, _ string, entry workspace.WorktreeAuditEntry) (string, error) {
		removed = append(removed, entry.Path)
		if strings.Contains(entry.Path, "first") {
			return "", errors.New("injected removal failure")
		}
		return "", nil
	}
	got := CloseLayout(req)
	if got.ExitCode != 0 || got.Outcome != "closed" || len(removed) != 2 {
		t.Fatalf("close = %+v, removal calls = %v", got, removed)
	}
	assertCloseWorktree(t, got, first, "kept", "remove_failed: injected removal failure")
	assertCloseWorktree(t, got, second, "removed", "")
}

func TestCloseLayoutWorktreeAuditFailureRemovesNothing(t *testing.T) {
	req := newVacantRexCloseRequest(t)
	project := closeWorktreeTempDir(t)
	path := filepath.Join(project, "seat")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	seedCloseWorktreeTicket(t, req, "claude", project, path)
	enableCloseWorktrees(&req, project)
	req.AuditWorktrees = func(context.Context, string) (workspace.WorktreeAudit, error) {
		return workspace.WorktreeAudit{}, errors.New("injected audit failure")
	}
	removeCalls := 0
	req.RemoveWorktree = func(context.Context, string, workspace.WorktreeAuditEntry) (string, error) {
		removeCalls++
		return "", nil
	}
	got := CloseLayout(req)
	if got.ExitCode != 0 || removeCalls != 0 || !strings.Contains(got.WorktreeError, "injected audit failure") {
		t.Fatalf("close = %+v, remove calls = %d", got, removeCalls)
	}
	assertCloseWorktree(t, got, path, "kept", "audit_failed")
}

func TestCloseLayoutRefusalSkipsWorktreeAudit(t *testing.T) {
	req := newVacantRexCloseRequest(t)
	req.Generation = "different"
	enableCloseWorktrees(&req, "")
	auditCalls := 0
	req.AuditWorktrees = func(context.Context, string) (workspace.WorktreeAudit, error) {
		auditCalls++
		return workspace.WorktreeAudit{}, nil
	}
	got := CloseLayout(req)
	if got.ExitCode != 6 || got.Reason != "generation_mismatch" || auditCalls != 0 {
		t.Fatalf("refused close = %+v, audit calls = %d", got, auditCalls)
	}
}

func TestCloseWorktreeKeepReason(t *testing.T) {
	tests := []struct {
		name  string
		entry workspace.WorktreeAuditEntry
		want  string
	}{
		{"primary", workspace.WorktreeAuditEntry{Primary: true}, "primary_checkout"},
		{"bare", workspace.WorktreeAuditEntry{Bare: true}, "bare_repository"},
		{"prunable", workspace.WorktreeAuditEntry{Prunable: true}, "prunable"},
		{"locked", workspace.WorktreeAuditEntry{Locked: true, LockReason: "owner"}, "locked: owner"},
		{"audit error", workspace.WorktreeAuditEntry{Err: "unknown"}, "audit_failed: unknown"},
		{"unmerged", workspace.WorktreeAuditEntry{}, "unmerged_or_unpushed"},
		{"dirty", workspace.WorktreeAuditEntry{Merged: true, Dirty: true}, "dirty_or_untracked"},
		{"fallback", workspace.WorktreeAuditEntry{Merged: true, Locked: true}, "locked"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := closeWorktreeKeepReason(test.entry); got != test.want {
				t.Fatalf("reason = %q, want %q", got, test.want)
			}
		})
	}
}

func enableCloseWorktrees(req *LayoutCloseRequest, project string) {
	req.RemoveWorktrees = true
	req.ProjectRoot = project
	req.LaunchRoots = func() ([]LaunchRoot, error) { return nil, nil }
}

func closeWorktreeTempDir(t *testing.T) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func seedCloseWorktreeTicket(t *testing.T, req LayoutCloseRequest, handle, project, cwd string) {
	t.Helper()
	binding, err := LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := NewExecutionTicket(ExecutionTicketRequest{
		Handle: handle, LaunchNonce: binding.LaunchNonce, Mode: AdapterModeMint,
		Provider: ClaudeProvider, ConversationID: binding.LaunchNonce,
		Backend: binding.Backend, Profile: binding.Profile,
		ProjectRoot: project, SessionRoot: req.Root.Base(), Cwd: cwd,
		ProviderExecutable: exe, AMQExecutable: exe, TargetArgv: []string{exe},
	})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireLease(req.Root, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(req.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
}

func assertCloseWorktree(t *testing.T, got LayoutCloseResult, path, outcome, reason string) {
	t.Helper()
	for _, worktree := range got.Worktrees {
		if worktree.Path == path {
			if worktree.Outcome != outcome || worktree.Reason != reason {
				t.Fatalf("worktree %s = %+v, want %s %s", path, worktree, outcome, reason)
			}
			return
		}
	}
	t.Fatalf("worktree %s missing from %+v", path, got.Worktrees)
}
