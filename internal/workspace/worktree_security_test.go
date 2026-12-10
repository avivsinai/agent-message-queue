package workspace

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

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestWorktreeRefusesForeignInheritedGitRepository(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	foreign := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "foreign"))
	path := filepath.Join(repo.Dir, ".worktrees", "coder")
	foreign.Run(t, "worktree", "add", "--detach", path, "HEAD")
	t.Setenv("GIT_DIR", filepath.Join(foreign.Dir, ".git"))
	t.Setenv("GIT_WORK_TREE", path)
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.repositoryformatversion")
	t.Setenv("GIT_CONFIG_VALUE_0", "0")

	_, err := Prepare(context.Background(), repo.Dir, &WorktreeDeclaration{Path: ".worktrees/coder"})
	if ErrorCode(err) != "worktree_foreign_path" {
		t.Fatalf("foreign GIT_DIR selected another repository's worktree: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(path, ".git"))
	if err != nil || !strings.Contains(string(data), foreign.Dir) {
		t.Fatalf("foreign worktree was changed: %q, %v", data, err)
	}
}

// Replacing a registered path with an unrelated repository used to pass reuse
// validation by combining the stale registry with the replacement's clean HEAD.
func TestWorktreeRefusesReplacedForeignRepository(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "project"))
	path := filepath.Join(repo.Dir, "seat")
	repo.Run(t, "worktree", "add", "--detach", path, "HEAD")
	if err := os.Rename(path, path+"-original"); err != nil {
		t.Fatal(err)
	}
	other := newWorktreeTestRepo(t, path)
	if err := os.WriteFile(filepath.Join(path, "foreign.txt"), []byte("foreign\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	other.Run(t, "add", "foreign.txt")
	other.Run(t, "commit", "--quiet", "-m", "foreign repository state")
	otherCommit := other.Run(t, "rev-parse", "HEAD")
	projectCommon := repo.Run(t, "rev-parse", "--path-format=absolute", "--git-common-dir")
	otherCommon := other.Run(t, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if projectCommon == otherCommon {
		t.Fatal("fixture did not create a foreign Git administrative identity")
	}

	prepared, err := Prepare(context.Background(), repo.Dir, &WorktreeDeclaration{Path: "seat"})
	if ErrorCode(err) != "worktree_foreign_path" {
		t.Fatalf("foreign replacement accepted as %s at commit %q: %v", prepared.Action, otherCommit, err)
	}
}

// A replacement linked checkout has the same common repository but must not
// inherit the stale registry entry's branch or launch ownership.
func TestWorktreeRefusesReplacedLinkedCheckout(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "project"))
	path := filepath.Join(repo.Dir, "seat")
	other := filepath.Join(repo.Dir, "other-seat")
	repo.Run(t, "worktree", "add", "--detach", path, "HEAD")
	repo.Run(t, "worktree", "add", "--detach", other, "HEAD")
	if err := os.Rename(path, path+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, path); err != nil {
		t.Fatal(err)
	}
	common := repo.Run(t, "rev-parse", "--path-format=absolute", "--git-common-dir")
	replacedCommon := repo.Run(t, "-C", path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if common != replacedCommon {
		t.Fatal("fixture did not retain one repository with two linked checkouts")
	}

	_, err := Prepare(context.Background(), repo.Dir, &WorktreeDeclaration{Path: "seat"})
	if ErrorCode(err) != "worktree_foreign_path" {
		t.Fatalf("replacement linked checkout accepted without its registered identity: %v", err)
	}
}

func TestWorktreeRefusesAliasedLinkedCheckoutBacklink(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "project"))
	path := filepath.Join(repo.Dir, "seat")
	repo.Run(t, "worktree", "add", "--detach", path, "HEAD")
	admin := repo.Run(t, "-C", path, "rev-parse", "--path-format=absolute", "--absolute-git-dir")
	backlink := filepath.Join(path, "git-link-alias")
	if err := os.WriteFile(filepath.Join(admin, "gitdir"), []byte(backlink+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".git", filepath.Join(path, "git-link-alias")); err != nil {
		t.Fatal(err)
	}
	_, err := Prepare(context.Background(), repo.Dir, &WorktreeDeclaration{Path: "seat"})
	if ErrorCode(err) != "worktree_foreign_path" {
		t.Fatalf("aliased checkout metadata accepted: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(path, "git-link-alias")); err != nil {
		t.Fatalf("refusal removed the aliased metadata target: %v", err)
	}
	if err := os.Rename(filepath.Join(admin, "gitdir"), filepath.Join(admin, "gitdir-data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(path, ".git"), filepath.Join(admin, "gitdir")); err != nil {
		t.Fatal(err)
	}
	_, err = Prepare(context.Background(), repo.Dir, &WorktreeDeclaration{Path: "seat"})
	if ErrorCode(err) != "worktree_foreign_path" {
		t.Fatalf("nonregular administrative metadata accepted: %v", err)
	}
}

func TestWorktreeDoesNotRunRepositoryGitExtensions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX process fixtures")
	}
	for _, test := range []struct {
		name      string
		filename  string
		configure func(repository testenv.GitRepo, executable, marker string)
	}{
		{
			name: "post checkout hook", filename: "post-checkout",
			configure: func(repository testenv.GitRepo, executable, _ string) {
				repository.Run(t, "config", "core.hooksPath", filepath.Dir(executable))
			},
		},
		{
			name: "fsmonitor", filename: "fsmonitor",
			configure: func(repository testenv.GitRepo, executable, marker string) {
				repository.Run(t, "config", "core.fsmonitor", executable+" "+marker)
			},
		},
		{
			name: "smudge filter", filename: "smudge-filter",
			configure: func(repository testenv.GitRepo, executable, marker string) {
				commitWorktreeAttributes(t, repository)
				repository.Run(t, "config", "filter.test.smudge", executable+" "+marker)
				repository.Run(t, "config", "filter.test.required", "true")
			},
		},
		{
			name: "filter process", filename: "filter-process",
			configure: func(repository testenv.GitRepo, executable, marker string) {
				commitWorktreeAttributes(t, repository)
				repository.Run(t, "config", "filter.test.process", executable+" "+marker)
				repository.Run(t, "config", "filter.test.required", "true")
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
			prepared, inspectErr := Prepare(context.Background(), repo.Dir, declaration)
			var applyErr error
			if inspectErr == nil {
				_, applyErr = Verify(context.Background(), repo.Dir, declaration, prepared)
			}
			if applyErr == nil {
				if err := os.WriteFile(filepath.Join(prepared.Path, "task.txt"), []byte("initial\nchanged\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				_, applyErr = Prepare(context.Background(), repo.Dir, declaration)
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

func commitWorktreeAttributes(t *testing.T, repository testenv.GitRepo) {
	t.Helper()
	writeWorktreeExecutable(t, filepath.Join(repository.Dir, ".gitattributes"), "* filter=test\n")
	repository.Run(t, "add", ".gitattributes")
	repository.Run(t, "commit", "--quiet", "-m", "fixture attributes")
}

func writeWorktreeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWorktreeRefusesLockedRegisteredPath(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	path := filepath.Join(repo.Dir, ".worktrees", "coder")
	repo.Run(t, "worktree", "add", "--detach", path, "HEAD")
	repo.Run(t, "worktree", "lock", "--reason", "initializing", path)
	_, err := Prepare(context.Background(), repo.Dir, &WorktreeDeclaration{Path: ".worktrees/coder"})
	if ErrorCode(err) != "worktree_locked" || !strings.Contains(err.Error(), "initializing") || !strings.Contains(err.Error(), "unlock") {
		t.Fatalf("locked worktree refusal = %v", err)
	}
}

func TestWorktreeRefusesSymlinkedSeatPath(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	target := filepath.Join(repo.Dir, "existing-worktree")
	repo.Run(t, "worktree", "add", "--detach", target, "HEAD")
	path := filepath.Join(repo.Dir, ".worktrees", "coder")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink fixture requires privilege: %v", err)
		}
		t.Fatal(err)
	}
	_, err := Prepare(context.Background(), repo.Dir, &WorktreeDeclaration{Path: ".worktrees/coder"})
	if ErrorCode(err) != "worktree_path_symlink" {
		t.Fatalf("symlinked seat path was not explicitly refused: %v", err)
	}
	// A declared child must also use the directory's real path.
	child := WorktreeDeclaration{Path: ".worktrees/coder/child"}
	if _, err := child.PathIn(repo.Dir); ErrorCode(err) != "worktree_path_symlink" {
		t.Fatalf("symlinked parent: %v", err)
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
	prepared, err := Prepare(context.Background(), repo, declaration)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := Verify(ctx, repo, declaration, prepared)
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
	repo.Run(t, "config", "log.showSignature", "true")
	repo.Run(t, "config", "gpg.program", script)
	addWorktreeUnsignedSignatureFixture(t, repo)

	if _, err := Prepare(context.Background(), repo.Dir, &WorktreeDeclaration{Path: ".worktrees/coder", Base: "HEAD"}); err != nil {
		t.Fatalf("read base commit date: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("reading a commit date executed the configured signature helper")
	}
}

// The commit has an unverified placeholder signature. Git invokes the
// configured helper for this object; no real signing material is needed.
func addWorktreeUnsignedSignatureFixture(t *testing.T, repo testenv.GitRepo) {
	t.Helper()
	object := fmt.Sprintf("tree %s\nparent %s\nauthor Fixture <fixture@example.invalid> 1700000000 +0000\ncommitter Fixture <fixture@example.invalid> 1700000000 +0000\ngpgsig -----BEGIN PGP SIGNATURE-----\n placeholder\n -----END PGP SIGNATURE-----\n\nfixture signed commit\n",
		repo.Run(t, "write-tree"), repo.Run(t, "rev-parse", "HEAD"))
	cmd := exec.Command("git", "hash-object", "-t", "commit", "-w", "--stdin")
	cmd.Dir, cmd.Env, cmd.Stdin = repo.Dir, repo.Env, strings.NewReader(object)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("create signature fixture: %v: %s", err, out)
	}
	repo.Run(t, "update-ref", "refs/heads/main", strings.TrimSpace(string(out)))
}

func TestWorktreeStatusDoesNotRunSubmoduleFilters(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX process fixture")
	}
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	child := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "child"))
	commitWorktreeAttributes(t, child)
	repo.Run(t, "-c", "protocol.file.allow=always", "submodule", "add", child.Dir, "module")
	repo.Run(t, "commit", "--quiet", "-m", "add submodule")
	script := filepath.Join(t.TempDir(), "submodule-filter")
	marker := filepath.Join(t.TempDir(), "submodule-filter-ran")
	writeWorktreeExecutable(t, script, "#!/bin/sh\nprintf ran > "+quoteWorktreeTestShell(marker)+"\ncat\n")
	if err := os.Chmod(script, 0o700); err != nil {
		t.Fatal(err)
	}
	submodule := filepath.Join(repo.Dir, "module")
	if out, err := exec.Command("git", "-C", submodule, "config", "filter.test.clean", script+" "+quoteWorktreeTestShell(marker)).CombinedOutput(); err != nil {
		t.Fatalf("configure submodule filter: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(submodule, "task.txt"), []byte("submodule change\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	root, err := filepath.EvalSymlinks(repo.Dir)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := observeWorktree(context.Background(), root, gitWorktreeRecord{Path: root}, root)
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
	source.Run(t, "config", "uploadpack.allowFilter", "true")
	clone := filepath.Join(t.TempDir(), "partial")
	cmd := exec.Command("git", "clone", "--quiet", "--no-checkout", "--no-hardlinks", "--filter=blob:none", "--config", "protocol.version=2", "file://"+filepath.ToSlash(source.Dir), clone)
	cmd.Env = source.Env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create partial clone fixture: %v: %s", err, out)
	}
	repo := source.At(clone)
	repo.Run(t, "config", "remote.origin.promisor", "true")
	repo.Run(t, "config", "remote.origin.partialclonefilter", "blob:none")
	marker := filepath.Join(t.TempDir(), "upload-pack-ran")
	script := filepath.Join(t.TempDir(), "upload-pack")
	writeWorktreeExecutable(t, script, "#!/bin/sh\nprintf ran > "+quoteWorktreeTestShell(marker)+"\n")
	if err := os.Chmod(script, 0o700); err != nil {
		t.Fatal(err)
	}
	repo.Run(t, "config", "remote.origin.uploadpack", script)

	declaration := &WorktreeDeclaration{Path: ".worktrees/coder", Base: "HEAD"}
	prepared, err := Prepare(context.Background(), repo.Dir, declaration)
	if err != nil {
		t.Fatalf("prepare a partial clone: %v", err)
	}
	_, err = Verify(context.Background(), repo.Dir, declaration, prepared)
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("creation fetched through the configured upload-pack command: %v", err)
	}
	if ErrorCode(err) != "worktree_fetch_required" {
		t.Fatalf("offline object refusal = %v", err)
	}
}
