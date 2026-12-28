//go:build darwin || linux

package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// seatInFolderOfAnotherQueue provisions the session queue
// <tmp>/git/.agent-mail/collab as coop init does, and a folder whose own coop
// init wrote an .amqrc for another queue. It enters that folder and returns
// the session queue and the folder.
func seatInFolderOfAnotherQueue(t *testing.T) (root, folder string) {
	t.Helper()
	tmp := secureTempDirForTest(t)
	base := filepath.Join(tmp, "git", ".agent-mail")
	if err := provisionCoopBaseAndSession(base, "collab", []string{"claude", "codex", "cursor"}); err != nil {
		t.Fatal(err)
	}
	folder = filepath.Join(tmp, "git", "other")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	clearJoinTestEnv(t)
	t.Chdir(folder)
	if _, err := captureStdout(t, func() error { return runCoopInit([]string{"--no-gitignore"}) }); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(base, "collab"), folder
}

// gitFolderWithItsOwnQueue makes dir/repo a Git repository with its own
// coop init queue and no .amqrc, so AMQ finds that queue from the
// repository alone. It enters the repository and returns it.
func gitFolderWithItsOwnQueue(t *testing.T, dir string) string {
	t.Helper()
	repo := filepath.Join(dir, "repo")
	if output, err := exec.Command("git", "init", "--quiet", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	t.Chdir(repo)
	if _, err := captureStdout(t, func() error { return runCoopInit([]string{"--no-gitignore"}) }); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(repo, ".amqrc")); err != nil {
		t.Fatal(err)
	}
	return repo
}

// setSeatEnvironment sets the environment amq coop exec --root root gives
// the seat me: a session root, so the pin carries the session name.
func setSeatEnvironment(t *testing.T, root, me string) {
	t.Helper()
	for _, entry := range buildCoopExecEnvironment(nil, root, me, coopSessionIdentity(root, "", root)) {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
	}
}

// publishLaunchStartupMarker publishes the Codex Startup hold of a launch
// that this test process stands in for.
func publishLaunchStartupMarker(t *testing.T, root string) {
	t.Helper()
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: launch.CodexProvider, Kind: wakeStartupKindResumeDir, Launch: &self}
	if _, _, err := captureEnvOutput(t, func() error { return publishStartupDialogMarker(root, "codex", marker, true, "codex") }); err != nil {
		t.Fatal(err)
	}
}

func wakeDialogHeld(root, me string) bool {
	_, err := os.Lstat(filepath.Join(fsq.AgentBase(root, me), wakeDialogFileName))
	return err == nil
}

const (
	codexPermissionInput = `{"session_id":"01a165af-5f6d-7270-bb60-671490b46ea1","turn_id":"t-1","hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"touch x"}}`
	codexPromptInput     = `{"session_id":"01a165af-5f6d-7270-bb60-671490b46ea1","turn_id":"t-2","hook_event_name":"UserPromptSubmit","prompt":"hello"}`
	claudePermissionJSON = `{"session_id":"5b1c2d3e-0000-4000-8000-000000000001","hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"touch x"}}`
	cursorPreToolInput   = `{"conversation_id":"c-1","generation_id":"g-1","hook_event_name":"preToolUse","tool_name":"Shell","tool_input":{"command":"touch x"}}`
)

// A pin whose root identity is not this root gets no waiver. In the folder
// of another queue, named by its .amqrc or found from its Git repository,
// the folder check refuses; in a folder without one the pin check refuses.
// With no AM_ROOT the folder's .amqrc picks its own queue, so the folder
// check passes and the seat's pin refuses that queue. Each time the hook
// writes nothing in either queue, exits 0, and says why on stderr.
func TestWakeDialogRefusalSaysWhyOnStderr(t *testing.T) {
	root, folder := seatInFolderOfAnotherQueue(t)
	plain := filepath.Join(filepath.Dir(folder), "plain")
	if err := os.MkdirAll(plain, 0o700); err != nil {
		t.Fatal(err)
	}
	repo := gitFolderWithItsOwnQueue(t, filepath.Dir(folder))
	setSeatEnvironment(t, root, "codex")
	seatID := os.Getenv(envRootID)
	otherID, _ := treeIdentityTokens(filepath.Dir(root), filepath.Dir(root))
	t.Setenv(envRootID, otherID)
	for _, tc := range []struct {
		name, dir, reason string
		noRoot            bool
	}{
		{"folder of another queue", folder, "conflicts with initialized repo-local root", false},
		{"Git repository of another queue without .amqrc", repo, "conflicts with initialized repo-local root", false},
		{"folder without a queue", plain, "session context mismatch", false},
		{"folder of another queue without AM_ROOT", folder, "session context mismatch", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(tc.dir)
			if tc.noRoot {
				t.Setenv(envRootID, seatID)
				setOptionalEnv(t, envRoot, "", false)
			}
			stdout, stderr, err := captureEnvOutput(t, func() error {
				return runWakeDialog([]string{"--harness", "codex", "open"}, strings.NewReader(codexPermissionInput))
			})
			// The seat's queue and the folders' queues are each two levels below git.
			markers, _ := filepath.Glob(filepath.Join(filepath.Dir(folder), "*", "*", "agents", "*", wakeDialogFileName))
			if err != nil || stdout != "" || !strings.Contains(stderr, "refusing wake dialog") || !strings.Contains(stderr, tc.reason) || len(markers) != 0 {
				t.Fatalf("err = %v, stdout = %q, stderr = %q, markers = %v", err, stdout, stderr, markers)
			}
		})
	}
}

// A seat started with a session root has a pin with a session name. When
// that pin names this exact root, it outranks the queue of the folder, named
// by the folder's .amqrc or found from its Git repository. So an open
// permission dialog gets its hold, and the prompt of the launch releases the
// Codex Startup hold. The installed hook commands run here as Codex, Claude
// Code and Cursor run them, under the user's shell; the test binary stands
// in for amq. Only Cursor's own reply is on stdout.
func TestInstalledDialogHooksUseTheSeatPinInAFolderOfAnotherQueue(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shells := []string{"/bin/sh"}
	if zsh, err := exec.LookPath("zsh"); err == nil {
		shells = append(shells, zsh)
	} else {
		t.Log("zsh is not installed; the hooks run under /bin/sh only")
	}
	store, err := codexDialogStore()
	if err != nil {
		t.Fatal(err)
	}
	root, folder := seatInFolderOfAnotherQueue(t)
	repo := gitFolderWithItsOwnQueue(t, filepath.Dir(folder))
	command := func(hooks []hookfile.CommandHook, event string) string {
		for _, hook := range hooks {
			if hook.Event == event {
				return hook.Command
			}
		}
		t.Fatalf("no %s hook", event)
		return ""
	}
	cases := []struct {
		name, dir, me, command, input, stdout string
		startup                               bool
	}{
		{"codex permission", folder, "codex", command(codexDialogHooks(bin, store), "PermissionRequest"), codexPermissionInput, "", false},
		{"codex startup", folder, "codex", command(codexDialogHooks(bin, store), "UserPromptSubmit"), codexPromptInput, "", true},
		{"codex startup in a Git repository of another queue", repo, "codex", command(codexDialogHooks(bin, store), "UserPromptSubmit"), codexPromptInput, "", true},
		{"claude permission", folder, "claude", command(dialogguard.ClaudeHooks(bin, []string{"PermissionRequest"}), "PermissionRequest"), claudePermissionJSON, "", false},
		{"cursor tool call", folder, "cursor", command(cursorDialogHooks(bin), "preToolUse"), cursorPreToolInput, "{}", false},
	}
	for _, shell := range shells {
		for _, tc := range cases {
			t.Run(filepath.Base(shell)+" "+tc.name, func(t *testing.T) {
				if err := os.RemoveAll(filepath.Join(fsq.AgentBase(root, tc.me), wakeDialogFileName)); err != nil {
					t.Fatal(err)
				}
				if tc.startup {
					publishLaunchStartupMarker(t, root)
				}
				setSeatEnvironment(t, root, tc.me)
				var stdout, stderr strings.Builder
				cmd := exec.Command(shell, "-c", tc.command)
				cmd.Dir = tc.dir
				cmd.Env = append(os.Environ(), cliHelperEnv+"=1", "AMQ_NO_UPDATE_CHECK=1")
				cmd.Stdin = strings.NewReader(tc.input)
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				_ = cmd.Run()
				// An open writes the hold; the launch prompt releases the Startup hold.
				if got := wakeDialogHeld(root, tc.me); got == tc.startup || stdout.String() != tc.stdout || stderr.Len() != 0 {
					t.Fatalf("held = %v, want %v; stdout = %q, stderr = %q", got, !tc.startup, stdout.String(), stderr.String())
				}
			})
		}
	}
}

// coop exec says at launch when amq commands typed in the seat refuse in
// this folder, and names the .amqrc that selects the other queue. An .amqrc
// that names the seat's own base gives no line.
func TestCoopExecWarnsWhenTheFolderSelectsAnotherQueue(t *testing.T) {
	root, folder := seatInFolderOfAnotherQueue(t)
	_, stderr, err := captureCoopExecStderr(t, []string{"--root", root, "--me", "codex", "--no-wake", "sh"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(stderr, "warning: ") != 1 || !strings.Contains(stderr, "warning: refusing amq commands typed here") ||
		!strings.Contains(stderr, "(selected by "+filepath.Join(folder, ".amqrc")+")") {
		t.Fatalf("another queue: stderr = %q", stderr)
	}

	same := filepath.Join(filepath.Dir(folder), "same")
	if err := os.MkdirAll(same, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(same)
	if _, err := captureStdout(t, func() error { return runCoopInit([]string{"--root", filepath.Dir(root), "--no-gitignore"}) }); err != nil {
		t.Fatal(err)
	}
	_, stderr, err = captureCoopExecStderr(t, []string{"--root", root, "--me", "codex", "--no-wake", "sh"})
	if err != nil || strings.Contains(stderr, "warning: ") {
		t.Fatalf("own base: err = %v, stderr = %q", err, stderr)
	}
}
