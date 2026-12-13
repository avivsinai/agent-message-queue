package launch

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

type closeWorktreeGitFixture struct {
	tmp  string
	repo string
}

func newCloseWorktreeGitFixture(t *testing.T) closeWorktreeGitFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX Git fixture")
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fixture := closeWorktreeGitFixture{tmp: tmp, repo: filepath.Join(tmp, "repo")}
	origin := filepath.Join(tmp, "origin.git")
	fixture.runGit(t, tmp, "init", "--bare", "-b", "main", origin)
	fixture.runGit(t, tmp, "clone", origin, fixture.repo)
	for name, content := range map[string]string{
		"README.md":  "base\n",
		".gitignore": ".env\nnotes/\nnested-repo/\n",
	} {
		if err := os.WriteFile(filepath.Join(fixture.repo, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fixture.runGit(t, fixture.repo, "add", "README.md", ".gitignore")
	fixture.runGit(t, fixture.repo, "commit", "-m", "base")
	fixture.runGit(t, fixture.repo, "push", "-u", "origin", "main")
	fixture.runGit(t, fixture.repo, "remote", "set-head", "origin", "main")
	return fixture
}

func (f closeWorktreeGitFixture) runGit(t *testing.T, dir string, args ...string) {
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

func (f closeWorktreeGitFixture) worktree(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(f.tmp, name)
	f.runGit(t, f.repo, "worktree", "add", "--detach", path, "origin/main")
	return path
}

// Review F1: non-force removal deleted ignored files, an ignored nested
// repository with an unpushed commit, and an assume-unchanged edit.
func TestCloseLayoutKeepsIgnoredAndHiddenFilesRealGit(t *testing.T) {
	tests := []struct {
		name   string
		reason string
		files  []string
		arm    func(*testing.T, closeWorktreeGitFixture, string)
	}{
		{
			name: "ignored files", reason: "ignored_files", files: []string{".env", "notes/private.txt"},
			arm: func(t *testing.T, _ closeWorktreeGitFixture, path string) {
				if err := os.Mkdir(filepath.Join(path, "notes"), 0o700); err != nil {
					t.Fatal(err)
				}
				for _, file := range []string{".env", "notes/private.txt"} {
					if err := os.WriteFile(filepath.Join(path, file), []byte("keep\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			},
		},
		{
			name: "ignored nested repository", reason: "ignored_files", files: []string{"nested-repo/commit.txt"},
			arm: func(t *testing.T, fixture closeWorktreeGitFixture, path string) {
				nested := filepath.Join(path, "nested-repo")
				if err := os.Mkdir(nested, 0o700); err != nil {
					t.Fatal(err)
				}
				fixture.runGit(t, nested, "init", "-b", "main", ".")
				if err := os.WriteFile(filepath.Join(nested, "commit.txt"), []byte("unpushed\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				fixture.runGit(t, nested, "add", "commit.txt")
				fixture.runGit(t, nested, "commit", "-m", "unpushed")
			},
		},
		{
			name: "assume unchanged edit", reason: "hidden_changes", files: []string{"README.md"},
			arm: func(t *testing.T, fixture closeWorktreeGitFixture, path string) {
				if err := os.WriteFile(filepath.Join(path, "README.md"), []byte("hidden edit\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				fixture.runGit(t, path, "update-index", "--assume-unchanged", "README.md")
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newCloseWorktreeGitFixture(t)
			path := fixture.worktree(t, "seat")
			test.arm(t, fixture, path)
			req := newVacantRexCloseRequest(t)
			seedCloseWorktreeTicket(t, req, "claude", fixture.repo, path)
			enableCloseWorktrees(&req, fixture.repo)
			got := CloseLayout(req)
			if got.ExitCode != 0 {
				t.Fatalf("close = %+v", got)
			}
			assertCloseWorktree(t, got, path, "kept", test.reason)
			for _, file := range test.files {
				if _, err := os.Stat(filepath.Join(path, file)); err != nil {
					t.Fatalf("protected file %s was removed: %v", file, err)
				}
			}
		})
	}
}

// Review F3: a commit made after the audit was previously lost.
func TestCloseLayoutKeepsHeadMovedDuringAuditRealGit(t *testing.T) {
	fixture := newCloseWorktreeGitFixture(t)
	path := fixture.worktree(t, "seat")
	req := newVacantRexCloseRequest(t)
	seedCloseWorktreeTicket(t, req, "claude", fixture.repo, path)
	enableCloseWorktrees(&req, fixture.repo)
	req.AuditWorktrees = func(ctx context.Context, root string) (workspace.WorktreeAudit, error) {
		audit, err := workspace.AuditWorktrees(ctx, root)
		if err != nil {
			return audit, err
		}
		if err := os.WriteFile(filepath.Join(path, "after-audit.txt"), []byte("new commit\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		fixture.runGit(t, path, "add", "after-audit.txt")
		fixture.runGit(t, path, "commit", "-m", "after audit")
		return audit, nil
	}
	got := CloseLayout(req)
	assertCloseWorktree(t, got, path, "kept", "head_moved")
	if _, err := os.Stat(filepath.Join(path, "after-audit.txt")); err != nil {
		t.Fatalf("commit created after the audit was lost: %v", err)
	}
}

// Review F2: inherited Git config and a worktree fsmonitor hook executed
// during removal.
func TestCloseLayoutRemoveWorktreesSanitizesGitEnvironmentRealGit(t *testing.T) {
	fixture := newCloseWorktreeGitFixture(t)
	path := fixture.worktree(t, "seat")
	marker := filepath.Join(fixture.tmp, "fsmonitor-ran")
	script := filepath.Join(fixture.tmp, "fsmonitor.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf ran > \""+marker+"\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	fixture.runGit(t, path, "config", "core.fsmonitor", script)
	req := newVacantRexCloseRequest(t)
	seedCloseWorktreeTicket(t, req, "claude", fixture.repo, path)
	enableCloseWorktrees(&req, fixture.repo)
	t.Setenv("GIT_DIR", filepath.Join(fixture.tmp, "not-a-repository"))
	t.Setenv("GIT_CONFIG_COUNT", "2")
	t.Setenv("GIT_CONFIG_KEY_0", "core.fsmonitor")
	t.Setenv("GIT_CONFIG_VALUE_0", script)
	t.Setenv("GIT_CONFIG_KEY_1", "core.hooksPath")
	t.Setenv("GIT_CONFIG_VALUE_1", fixture.tmp)
	got := CloseLayout(req)
	assertCloseWorktree(t, got, path, "removed", "")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("worktree hook ran during close: %v", err)
	}
}

// Review F4: a worktree named by another open session's ticket was removed.
// A seat whose cwd lies inside that worktree owns it too.
func TestCloseLayoutKeepsWorktreeUsedByOtherSession(t *testing.T) {
	for _, nested := range []bool{false, true} {
		name := "exact"
		if nested {
			name = "nested cwd"
		}
		t.Run(name, func(t *testing.T) {
			req := newVacantRexCloseRequest(t)
			project := closeWorktreeTempDir(t)
			path := filepath.Join(project, "seat")
			otherCwd := path
			if nested {
				otherCwd = filepath.Join(path, "pkg")
			}
			if err := os.MkdirAll(otherCwd, 0o700); err != nil {
				t.Fatal(err)
			}
			seedCloseWorktreeTicket(t, req, "claude", project, path)
			hint := otherSessionHint(t, project, otherCwd)
			enableCloseWorktrees(&req, project)
			req.LaunchRoots = func() ([]LaunchRoot, error) { return []LaunchRoot{hint}, nil }
			auditCalls := 0
			req.AuditWorktrees = func(context.Context, string) (workspace.WorktreeAudit, error) {
				auditCalls++
				return workspace.WorktreeAudit{}, nil
			}
			got := CloseLayout(req)
			assertCloseWorktree(t, got, path, "kept", "used_by_other_session")
			if auditCalls != 0 {
				t.Fatalf("shared worktree reached audit %d times", auditCalls)
			}
		})
	}
}

// Review F4: an alias path did not match the canonical audit path, so close
// removed a worktree used by another session.
func TestCloseLayoutKeepsSymlinkedOtherSessionWorktreeRealGit(t *testing.T) {
	fixture := newCloseWorktreeGitFixture(t)
	path := fixture.worktree(t, "seat")
	alias := filepath.Join(fixture.tmp, "alias")
	if err := os.Symlink(fixture.tmp, alias); err != nil {
		t.Fatal(err)
	}
	hint := otherSessionHint(t, fixture.repo, filepath.Join(alias, "seat"))
	req := newVacantRexCloseRequest(t)
	seedCloseWorktreeTicket(t, req, "claude", fixture.repo, path)
	enableCloseWorktrees(&req, fixture.repo)
	req.LaunchRoots = func() ([]LaunchRoot, error) { return []LaunchRoot{hint}, nil }
	got := CloseLayout(req)
	assertCloseWorktree(t, got, path, "kept", "used_by_other_session")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("symlinked other-session worktree was removed: %v", err)
	}
}

func otherSessionHint(t *testing.T, project, cwd string) LaunchRoot {
	t.Helper()
	other := newExecutionFixture(t)
	ticket, err := NewExecutionTicket(ExecutionTicketRequest{
		Handle: "claude", LaunchNonce: testLaunchNonce, Mode: AdapterModeMint,
		Provider: ClaudeProvider, ConversationID: testLaunchNonce,
		ProjectRoot: project, SessionRoot: other.session, Cwd: cwd,
		ProviderExecutable: other.provider, AMQExecutable: other.amq, TargetArgv: []string{other.provider},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Old records can retain the path form supplied by the caller rather than
	// the canonical form used by git worktree list.
	ticket.Cwd = cwd
	lease, err := AcquireLease(other.root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(other.root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	rootIdentity, err := stableTreeIdentity(other.root.Base())
	if err != nil {
		t.Fatal(err)
	}
	projectIdentity, err := stableTreeIdentity(project)
	if err != nil {
		t.Fatal(err)
	}
	return LaunchRoot{
		Session: "session", Project: project, Root: other.root.Base(),
		ProjectIdentity: projectIdentity, RootIdentity: rootIdentity,
	}
}

// Review F5: a ticket naming a second project removed that project's worktree.
func TestCloseLayoutKeepsTicketProjectMismatch(t *testing.T) {
	req := newVacantRexCloseRequest(t)
	project := closeWorktreeTempDir(t)
	otherProject := closeWorktreeTempDir(t)
	path := filepath.Join(otherProject, "seat")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	seedCloseWorktreeTicket(t, req, "claude", otherProject, path)
	enableCloseWorktrees(&req, project)
	auditCalls := 0
	req.AuditWorktrees = func(context.Context, string) (workspace.WorktreeAudit, error) {
		auditCalls++
		return workspace.WorktreeAudit{}, nil
	}
	got := CloseLayout(req)
	assertCloseWorktree(t, got, path, "kept", "ticket_project_mismatch")
	if auditCalls != 0 {
		t.Fatalf("mismatched project reached audit %d times", auditCalls)
	}
}
