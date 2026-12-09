package launch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestWorktreeRefusesForeignInheritedGitRepository(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	foreign := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "foreign"))
	path := filepath.Join(repo.dir, ".worktrees", "coder")
	foreign.run(t, "worktree", "add", "--detach", path, "HEAD")
	t.Setenv("GIT_DIR", filepath.Join(foreign.dir, ".git"))
	t.Setenv("GIT_WORK_TREE", path)
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.repositoryformatversion")
	t.Setenv("GIT_CONFIG_VALUE_0", "0")

	_, err := inspectWorktree(context.Background(), repo.dir, &WorktreeDeclaration{Path: ".worktrees/coder"})
	if worktreeCode(err) != "worktree_foreign_path" {
		t.Fatalf("foreign GIT_DIR selected another repository's worktree: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(path, ".git"))
	if err != nil || !strings.Contains(string(data), foreign.dir) {
		t.Fatalf("foreign worktree was changed: %q, %v", data, err)
	}
}

func TestWorktreeDoesNotRunRepositoryGitExtensions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX process fixtures")
	}
	for _, test := range []struct {
		name      string
		filename  string
		configure func(repository worktreeTestRepo, executable, marker string)
	}{
		{
			name: "post checkout hook", filename: "post-checkout",
			configure: func(repository worktreeTestRepo, executable, _ string) {
				repository.run(t, "config", "core.hooksPath", filepath.Dir(executable))
			},
		},
		{
			name: "fsmonitor", filename: "fsmonitor",
			configure: func(repository worktreeTestRepo, executable, marker string) {
				repository.run(t, "config", "core.fsmonitor", executable+" "+marker)
			},
		},
		{
			name: "smudge filter", filename: "smudge-filter",
			configure: func(repository worktreeTestRepo, executable, marker string) {
				commitWorktreeAttributes(t, repository)
				repository.run(t, "config", "filter.test.smudge", executable+" "+marker)
				repository.run(t, "config", "filter.test.required", "true")
			},
		},
		{
			name: "filter process", filename: "filter-process",
			configure: func(repository worktreeTestRepo, executable, marker string) {
				commitWorktreeAttributes(t, repository)
				repository.run(t, "config", "filter.test.process", executable+" "+marker)
				repository.run(t, "config", "filter.test.required", "true")
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
			script := filepath.Join(t.TempDir(), test.filename)
			marker := filepath.Join(t.TempDir(), "extension-ran")
			writeWorktreeExecutable(t, script, fmt.Sprintf("#!/bin/sh\nprintf ran > %s\ncat\n", quoteWorktreeTestShell(marker)))
			if err := os.Chmod(script, 0o700); err != nil {
				t.Fatal(err)
			}
			test.configure(repo, script, marker)

			declaration := &WorktreeDeclaration{Path: ".worktrees/coder"}
			prepared, inspectErr := inspectWorktree(context.Background(), repo.dir, declaration)
			var applyErr error
			if inspectErr == nil {
				_, applyErr = applyPreparedWorktree(context.Background(), repo.dir, declaration, prepared)
			}
			if applyErr == nil {
				if err := os.WriteFile(filepath.Join(prepared.Path, "task.txt"), []byte("initial\nchanged\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				_, applyErr = inspectWorktree(context.Background(), repo.dir, declaration)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("repository extension ran; inspect error = %v, apply error = %v", inspectErr, applyErr)
			}
			if inspectErr != nil || applyErr != nil {
				t.Fatalf("safe Git commands failed: inspect = %v, apply = %v", inspectErr, applyErr)
			}
		})
	}
}

func commitWorktreeAttributes(t *testing.T, repository worktreeTestRepo) {
	t.Helper()
	writeWorktreeExecutable(t, filepath.Join(repository.dir, ".gitattributes"), "* filter=test\n")
	repository.run(t, "add", ".gitattributes")
	repository.run(t, "commit", "--quiet", "-m", "fixture attributes")
}

func writeWorktreeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWorktreeRefusesLockedRegisteredPath(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	path := filepath.Join(repo.dir, ".worktrees", "coder")
	repo.run(t, "worktree", "add", "--detach", path, "HEAD")
	repo.run(t, "worktree", "lock", "--reason", "initializing", path)
	_, err := inspectWorktree(context.Background(), repo.dir, &WorktreeDeclaration{Path: ".worktrees/coder"})
	if worktreeCode(err) != "worktree_locked" || !strings.Contains(err.Error(), "initializing") || !strings.Contains(err.Error(), "unlock") {
		t.Fatalf("locked worktree refusal = %v", err)
	}
}

func TestWorktreeRefusesSymlinkedSeatPath(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	target := filepath.Join(repo.dir, "existing-worktree")
	repo.run(t, "worktree", "add", "--detach", target, "HEAD")
	path := filepath.Join(repo.dir, ".worktrees", "coder")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink fixture requires privilege: %v", err)
		}
		t.Fatal(err)
	}
	_, err := inspectWorktree(context.Background(), repo.dir, &WorktreeDeclaration{Path: ".worktrees/coder"})
	if worktreeCode(err) != "worktree_path_symlink" {
		t.Fatalf("symlinked seat path was not explicitly refused: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(target, "task.txt"))
	if err != nil || string(data) != "initial\n" {
		t.Fatalf("registered target changed: %q, %v", data, err)
	}
}

func TestWorktreeCreationFinishesAfterCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX process fixture")
	}
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	canonicalRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(t.TempDir(), "started")
	finished := filepath.Join(t.TempDir(), "finished")
	bin := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
case " $* " in
*"config --local "*) exit 1 ;;
*"worktree list "*) printf 'worktree %%s\0HEAD 1111111111111111111111111111111111111111\0branch refs/heads/main\0\0' %s ;;
*"rev-parse "*) printf '1111111111111111111111111111111111111111\n' ;;
*"show -s "*) printf '2024-01-02T03:04:05Z\n' ;;
*"check-ignore "*) exit 1 ;;
*"worktree add "*)
  : > %s
  sleep 0.25
  : > %s
  ;;
esac
`, quoteWorktreeTestShell(canonicalRepo), quoteWorktreeTestShell(ready), quoteWorktreeTestShell(finished))
	writeWorktreeExecutable(t, filepath.Join(bin, "git"), script)
	if err := os.Chmod(filepath.Join(bin, "git"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	declaration := &WorktreeDeclaration{Path: ".worktrees/coder", Base: "HEAD"}
	prepared, err := inspectWorktree(context.Background(), repo, declaration)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := applyPreparedWorktree(ctx, repo, declaration, prepared)
		done <- err
	}()
	for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if time.Since(start) > 2*time.Second {
			t.Fatal("mutating Git command did not start")
		}
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled creation was promoted without a fresh inspection")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("mutating Git command did not finish after cancellation")
	}
	if _, err := os.Stat(finished); !os.IsNotExist(err) {
		return
	}
	t.Fatal("cancellation killed the mutating Git process before it finished")
}

func quoteWorktreeTestShell(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
