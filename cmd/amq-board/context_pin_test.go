package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Regression for agent-message-queue-2arp: amq-board fails closed with exit 5
// when the working directory resolves to a different project than the ambient
// pinned AM_BASE_ROOT/AM_ROOT, while keeping the main repo and its linked Git
// worktrees allowed.
func TestResolveBoardSelectionRefusesCrossProjectWorkingDir(t *testing.T) {
	t.Parallel()
	exe := buildAnswerCLI(t)
	home := t.TempDir()
	rootDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	gitRun := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Board Test",
			"GIT_AUTHOR_EMAIL=board@example.invalid",
			"GIT_COMMITTER_NAME=Board Test",
			"GIT_COMMITTER_EMAIL=board@example.invalid",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
		}
	}

	// 1. Pinned project (main checkout + linked Git worktree).
	pinnedRepo := filepath.Join(rootDir, "pinned-repo")
	if err := os.MkdirAll(pinnedRepo, 0o700); err != nil {
		t.Fatal(err)
	}
	gitRun(pinnedRepo, "init", "-q", "-b", "main")
	gitRun(pinnedRepo, "commit", "--allow-empty", "-q", "-m", "init")
	pinnedBase := filepath.Join(pinnedRepo, ".agent-mail")
	if err := os.WriteFile(filepath.Join(pinnedRepo, ".amqrc"), []byte(`{"root":".agent-mail","project":"pinned"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	initCmd := exec.Command(exe, "init", "--root", pinnedBase, "--agents", "user,coder")
	initCmd.Dir = pinnedRepo
	initCmd.Env = []string{"HOME=" + home, "USERPROFILE=" + home, "PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot"), "AMQ_NO_UPDATE_CHECK=1"}
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("amq init pinned: %v\n%s", err, out)
	}
	pinnedBaseID, err := fsq.StableTreeIdentity(pinnedBase)
	if err != nil {
		t.Fatal(err)
	}

	linkedWT := filepath.Join(rootDir, "pinned-wt")
	gitRun(pinnedRepo, "worktree", "add", "--detach", "-q", linkedWT, "HEAD")

	// 2. Separate copied project with its own .amqrc and .agent-mail.
	copyRepo := filepath.Join(rootDir, "copy-repo")
	if err := os.MkdirAll(copyRepo, 0o700); err != nil {
		t.Fatal(err)
	}
	gitRun(copyRepo, "init", "-q", "-b", "main")
	copyBase := filepath.Join(copyRepo, ".agent-mail")
	if err := os.WriteFile(filepath.Join(copyRepo, ".amqrc"), []byte(`{"root":".agent-mail","project":"copy"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	initCopy := exec.Command(exe, "init", "--root", copyBase, "--agents", "user,coder")
	initCopy.Dir = copyRepo
	initCopy.Env = []string{"HOME=" + home, "USERPROFILE=" + home, "PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot"), "AMQ_NO_UPDATE_CHECK=1"}
	if out, err := initCopy.CombinedOutput(); err != nil {
		t.Fatalf("amq init copy: %v\n%s", err, out)
	}

	// 3. Separate Git repository without its own .amqrc/.agent-mail.
	otherGitRepo := filepath.Join(rootDir, "other-git-repo")
	if err := os.MkdirAll(otherGitRepo, 0o700); err != nil {
		t.Fatal(err)
	}
	gitRun(otherGitRepo, "init", "-q", "-b", "main")

	pinnedEnv := []string{
		"HOME=" + home,
		"USERPROFILE=" + home,
		"PATH=" + os.Getenv("PATH"),
		"SystemRoot=" + os.Getenv("SystemRoot"),
		"AMQ_NO_UPDATE_CHECK=1",
		"AM_ROOT=" + pinnedBase,
		"AM_ROOT_ID=" + pinnedBaseID,
		"AM_BASE_ROOT=" + pinnedBase,
		"AM_BASE_ROOT_ID=" + pinnedBaseID,
		"AM_ME=coder",
	}
	runner := execRunner{amqExe: exe, amqEnv: pinnedEnv}

	// Main checkout and linked worktree of the pinned project stay allowed.
	for _, allowed := range []struct {
		name string
		dir  string
	}{
		{name: "main_repo", dir: pinnedRepo},
		{name: "linked_worktree", dir: linkedWT},
	} {
		t.Run(allowed.name, func(t *testing.T) {
			store, _, err := resolveBoardSelection(t.Context(), newEnv(allowed.dir, runner), boardSelection{})
			if err != nil {
				t.Fatalf("resolveBoardSelection(%s) unexpectedly refused: %v", allowed.dir, err)
			}
			if store.BaseRoot != pinnedBase {
				t.Fatalf("store.BaseRoot = %q, want %q", store.BaseRoot, pinnedBase)
			}
		})
	}

	// Separate project with .amqrc/.agent-mail and separate Git repo both refuse with exit 5.
	for _, refused := range []struct {
		name     string
		dir      string
		wantRoot string
	}{
		{name: "separate_project_amqrc", dir: copyRepo, wantRoot: copyBase},
		{name: "separate_git_repo", dir: otherGitRepo, wantRoot: otherGitRepo},
	} {
		t.Run(refused.name, func(t *testing.T) {
			_, _, err := resolveBoardSelection(t.Context(), newEnv(refused.dir, runner), boardSelection{})
			if err == nil {
				t.Fatalf("resolveBoardSelection(%s) succeeded across projects, want exit %d refusal", refused.dir, exitcode.ExitContextMismatch)
			}
			if got := exitcode.GetExitCode(err); got != exitcode.ExitContextMismatch {
				t.Fatalf("exit code = %d, want %d (err: %v)", got, exitcode.ExitContextMismatch, err)
			}
			msg := err.Error()
			for _, want := range []string{refused.wantRoot, pinnedBase, "unset AM_ROOT", "cd"} {
				if !strings.Contains(msg, want) {
					t.Fatalf("refusal %q missing %q", msg, want)
				}
			}
		})
	}

	// Changing a previously allowed worktree's local .amqrc to point at another
	// project must fail closed on subsequent amqValidate checks, while an
	// explicit --root selection stays allowed.
	t.Run("route_change_stops_validation_and_keeps_explicit_root", func(t *testing.T) {
		_, pinned, err := resolveBoardSelection(t.Context(), newEnv(linkedWT, runner), boardSelection{})
		if err != nil {
			t.Fatalf("initial resolveBoardSelection(linkedWT): %v", err)
		}
		validate := pinned.Run.(execRunner).amqValidate
		if err := validate(t.Context()); err != nil {
			t.Fatalf("initial amqValidate(linkedWT): %v", err)
		}
		rcPath := filepath.Join(linkedWT, ".amqrc")
		if err := os.WriteFile(rcPath, []byte(`{"root":"../copy-repo/.agent-mail"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(rcPath) })
		err = validate(t.Context())
		if err == nil {
			t.Fatalf("amqValidate succeeded after local .amqrc pointed to %s, want exit %d refusal", copyBase, exitcode.ExitContextMismatch)
		}
		if got := exitcode.GetExitCode(err); got != exitcode.ExitContextMismatch {
			t.Fatalf("amqValidate exit code = %d, want %d (err: %v)", got, exitcode.ExitContextMismatch, err)
		}
		msg := err.Error()
		for _, want := range []string{copyBase, pinnedBase, "unset AM_ROOT", "cd"} {
			if !strings.Contains(msg, want) {
				t.Fatalf("amqValidate refusal %q missing %q", msg, want)
			}
		}
		store, explicitPinned, err := resolveBoardSelection(t.Context(), newEnv(linkedWT, runner), boardSelection{root: pinnedBase})
		if err != nil {
			t.Fatalf("explicit --root resolveBoardSelection(linkedWT) refused: %v", err)
		}
		if store.BaseRoot != pinnedBase {
			t.Fatalf("explicit --root store.BaseRoot = %q, want %q", store.BaseRoot, pinnedBase)
		}
		if err := explicitPinned.Run.(execRunner).amqValidate(t.Context()); err != nil {
			t.Fatalf("explicit --root amqValidate(linkedWT) refused: %v", err)
		}
	})

	t.Run("recreated_root_maps_exit5_to_identity", func(t *testing.T) {
		_, pinned, err := resolveBoardSelection(t.Context(), newEnv(pinnedRepo, runner), boardSelection{})
		if err != nil {
			t.Fatal(err)
		}
		validate := pinned.Run.(execRunner).amqValidate
		if err := os.Remove(filepath.Join(pinnedRepo, ".amqrc")); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := os.RemoveAll(pinnedBase); err != nil {
			t.Fatal(err)
		}
		recreate := exec.Command(exe, "init", "--root", pinnedBase, "--agents", "user,coder")
		recreate.Dir = pinnedRepo
		recreate.Env = []string{"HOME=" + home, "USERPROFILE=" + home, "PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot"), "AMQ_NO_UPDATE_CHECK=1"}
		if out, err := recreate.CombinedOutput(); err != nil {
			t.Fatalf("recreate pinned root: %v\n%s", err, out)
		}
		if err := validate(t.Context()); !errors.Is(err, errAMQContextChanged) {
			t.Fatalf("recreated-root validation = %v; want errAMQContextChanged", err)
		}
	})
}
