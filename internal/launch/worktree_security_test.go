package launch

import (
	"context"
	"fmt"
	"os"
	"os/exec"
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

func TestWorktreeCommitDateDoesNotRunSignatureHelper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX process fixture")
	}
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	script := filepath.Join(t.TempDir(), "signature-helper")
	marker := filepath.Join(t.TempDir(), "signature-ran")
	writeWorktreeExecutable(t, script, "#!/bin/sh\nprintf ran > "+quoteWorktreeTestShell(marker)+"\n")
	if err := os.Chmod(script, 0o700); err != nil {
		t.Fatal(err)
	}
	repo.run(t, "config", "log.showSignature", "true")
	repo.run(t, "config", "gpg.program", script)
	addWorktreeUnsignedSignatureFixture(t, repo)

	if _, err := inspectWorktree(context.Background(), repo.dir, &WorktreeDeclaration{Path: ".worktrees/coder", Base: "HEAD"}); err != nil {
		t.Fatalf("read base commit date: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("reading a commit date executed the configured signature helper")
	}
}

// The commit has an unverified placeholder signature. Git invokes the
// configured helper for this object; no real signing material is needed.
func addWorktreeUnsignedSignatureFixture(t *testing.T, repo worktreeTestRepo) {
	t.Helper()
	object := fmt.Sprintf("tree %s\nparent %s\nauthor Fixture <fixture@example.invalid> 1700000000 +0000\ncommitter Fixture <fixture@example.invalid> 1700000000 +0000\ngpgsig -----BEGIN PGP SIGNATURE-----\n placeholder\n -----END PGP SIGNATURE-----\n\nfixture signed commit\n",
		repo.run(t, "write-tree"), repo.run(t, "rev-parse", "HEAD"))
	cmd := exec.Command("git", "hash-object", "-t", "commit", "-w", "--stdin")
	cmd.Dir, cmd.Env, cmd.Stdin = repo.dir, repo.env, strings.NewReader(object)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("create signature fixture: %v: %s", err, out)
	}
	repo.run(t, "update-ref", "refs/heads/main", strings.TrimSpace(string(out)))
}

func TestWorktreeStatusDoesNotRunSubmoduleFilters(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX process fixture")
	}
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	child := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "child"))
	commitWorktreeAttributes(t, child)
	repo.run(t, "-c", "protocol.file.allow=always", "submodule", "add", child.dir, "module")
	repo.run(t, "commit", "--quiet", "-m", "add submodule")
	script := filepath.Join(t.TempDir(), "submodule-filter")
	marker := filepath.Join(t.TempDir(), "submodule-filter-ran")
	writeWorktreeExecutable(t, script, "#!/bin/sh\nprintf ran > "+quoteWorktreeTestShell(marker)+"\ncat\n")
	if err := os.Chmod(script, 0o700); err != nil {
		t.Fatal(err)
	}
	submodule := filepath.Join(repo.dir, "module")
	if out, err := exec.Command("git", "-C", submodule, "config", "filter.test.clean", script+" "+quoteWorktreeTestShell(marker)).CombinedOutput(); err != nil {
		t.Fatalf("configure submodule filter: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(submodule, "task.txt"), []byte("submodule change\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	facts, err := observeWorktree(context.Background(), gitWorktreeRecord{Path: repo.dir}, repo.dir)
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("status executed a submodule filter; facts = %+v", facts)
	}
	if err != nil || facts.Dirty {
		t.Fatalf("submodule changes were not ignored: facts = %+v, err = %v", facts, err)
	}
}

func TestWorktreeCreationDoesNotFetchMissingObjects(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX process fixture")
	}
	source := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "source"))
	source.run(t, "config", "uploadpack.allowFilter", "true")
	clone := filepath.Join(t.TempDir(), "partial")
	cmd := exec.Command("git", "clone", "--quiet", "--no-checkout", "--no-hardlinks", "--filter=blob:none", "--config", "protocol.version=2", "file://"+filepath.ToSlash(source.dir), clone)
	cmd.Env = source.env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create partial clone fixture: %v: %s", err, out)
	}
	repo := worktreeTestRepo{dir: clone, env: source.env}
	repo.run(t, "config", "remote.origin.promisor", "true")
	repo.run(t, "config", "remote.origin.partialclonefilter", "blob:none")
	marker := filepath.Join(t.TempDir(), "upload-pack-ran")
	script := filepath.Join(t.TempDir(), "upload-pack")
	writeWorktreeExecutable(t, script, "#!/bin/sh\nprintf ran > "+quoteWorktreeTestShell(marker)+"\n")
	if err := os.Chmod(script, 0o700); err != nil {
		t.Fatal(err)
	}
	repo.run(t, "config", "remote.origin.uploadpack", script)

	declaration := &WorktreeDeclaration{Path: ".worktrees/coder", Base: "HEAD"}
	prepared, err := inspectWorktree(context.Background(), repo.dir, declaration)
	if err != nil {
		t.Fatalf("prepare a partial clone: %v", err)
	}
	_, err = applyPreparedWorktree(context.Background(), repo.dir, declaration, prepared)
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("creation fetched through the configured upload-pack command: %v", err)
	}
	if worktreeCode(err) != "worktree_fetch_required" {
		t.Fatalf("offline object refusal = %v", err)
	}
}
