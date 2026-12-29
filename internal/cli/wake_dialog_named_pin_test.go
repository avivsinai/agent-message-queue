//go:build darwin || linux

package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/creack/pty"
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

// Regression test for the field report in #3080: a pin whose root identity
// is not this root gets no waiver, and each refusal says why. The hook
// writes nothing in either queue, exits 0, and names the reason on stderr.
//
// Review finding on #3080: the seat's pin is checked before the folder, so a
// pin with another root identity names the identity mismatch, also in the
// folder of another queue, named by its .amqrc or found from its Git
// repository. With no AM_ROOT the folder's .amqrc picks its own queue, and
// the seat's pin refuses that queue. A pin with no identity tokens gets no
// waiver either, so the folder check still refuses it there.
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
	const (
		identity = "session context mismatch"
		folderQ  = "conflicts with initialized repo-local root"
	)
	for _, tc := range []struct {
		name, dir, reason, notReason string
		noRoot, noIdentity           bool
	}{
		{"folder of another queue", folder, identity, folderQ, false, false},
		{"Git repository of another queue without .amqrc", repo, identity, folderQ, false, false},
		{"folder without a queue", plain, identity, folderQ, false, false},
		{"folder of another queue without AM_ROOT", folder, identity, folderQ, true, false},
		{"pin with no identity tokens in the folder of another queue", folder, folderQ, identity, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(tc.dir)
			if tc.noRoot {
				t.Setenv(envRootID, seatID)
				setOptionalEnv(t, envRoot, "", false)
			}
			if tc.noIdentity {
				setOptionalEnv(t, envRootID, "", false)
				setOptionalEnv(t, envBaseRootID, "", false)
			}
			stdout, stderr, err := captureEnvOutput(t, func() error {
				return runWakeDialog([]string{"--harness", "codex", "open"}, strings.NewReader(codexPermissionInput))
			})
			// The seat's queue and the folders' queues are each two levels below git.
			markers, _ := filepath.Glob(filepath.Join(filepath.Dir(folder), "*", "*", "agents", "*", wakeDialogFileName))
			if err != nil || stdout != "" || !strings.Contains(stderr, "refusing wake dialog") || !strings.Contains(stderr, tc.reason) ||
				strings.Contains(stderr, tc.notReason) || len(markers) != 0 {
				t.Fatalf("err = %v, stdout = %q, stderr = %q, markers = %v", err, stdout, stderr, markers)
			}
		})
	}
}

// Regression test for the field report in #3080: a seat started with a
// session root has a pin with a session name. When that pin names this exact
// root, it outranks the queue of the folder, named by the folder's .amqrc or
// found from its Git repository. So an open permission dialog gets its hold,
// and the prompt of the launch releases the Codex Startup hold. The installed
// hook commands run here as Codex, Claude Code and Cursor run them, under the
// user's shell; the test binary stands in for amq. Only Cursor's own reply is
// on stdout.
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

// folderWarning is the line that coop exec prints at launch when amq
// commands typed in the seat will refuse in its folder dir.
func folderWarning(dir, root, local, amqrc string) string {
	if amqrc != "" {
		amqrc = " (selected by " + amqrc + ")"
	}
	return "warning: amq commands typed in " + dir + " will refuse: the seat uses " + root +
		", but the folder selects " + local + amqrc + ". Pass --root " + root + " to them, or start the seat in another folder.\n"
}

// Regression test for the field report in #3080: coop exec says at launch
// when amq commands typed in the seat will refuse in its folder. An .amqrc
// that names the seat's own base gives no line.
//
// Review finding on #3080: the line says what will refuse, names the seat's
// queue first, and gives --root with the seat's queue as the first remedy.
// The check reads AM_ROOT from the seat's environment, as a command typed in
// the seat does, so a folder whose .amqrc cannot be parsed still gets the
// line: AM_ROOT outranks that .amqrc, and the folder's .agent-mail selects
// its queue.
func TestCoopExecWarnsWhenTheFolderSelectsAnotherQueue(t *testing.T) {
	root, folder := seatInFolderOfAnotherQueue(t)
	local := filepath.Join(folder, ".agent-mail", "collab")
	start := func() string {
		t.Helper()
		_, stderr, err := captureCoopExecStderr(t, []string{"--root", root, "--me", "codex", "--no-wake", "sh"})
		if err != nil {
			t.Fatal(err)
		}
		return stderr
	}
	if stderr := start(); strings.Count(stderr, "warning: ") != 1 || !strings.Contains(stderr, folderWarning(folder, root, local, filepath.Join(folder, ".amqrc"))) {
		t.Fatalf("another queue: stderr = %q", stderr)
	}

	if err := os.WriteFile(filepath.Join(folder, ".amqrc"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if stderr := start(); strings.Count(stderr, "warning: ") != 1 || !strings.Contains(stderr, folderWarning(folder, root, local, "")) {
		t.Fatalf(".amqrc that cannot be parsed: stderr = %q", stderr)
	}

	same := filepath.Join(filepath.Dir(folder), "same")
	if err := os.MkdirAll(same, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(same)
	if _, err := captureStdout(t, func() error { return runCoopInit([]string{"--root", filepath.Dir(root), "--no-gitignore"}) }); err != nil {
		t.Fatal(err)
	}
	if stderr := start(); strings.Contains(stderr, "warning: ") {
		t.Fatalf("own base: stderr = %q", stderr)
	}
}

// Review finding on #3080: Codex started with -C or --cd works in that
// folder, so the launch line checks that folder and not the one where coop
// exec starts. From the folder of another queue with -C to a folder of the
// seat's own base there is no line; from that folder with --cd to the
// folder of another queue there is one. A Git repository with its own queue
// and no .amqrc gets the line too: the queue found there is read in that
// repository, not in the folder where coop exec starts.
func TestCoopExecWarnsForTheFolderWhereCodexWorks(t *testing.T) {
	setCodexTerminalForTest(t, "xterm-256color")
	master, terminal, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	stdin, stdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = terminal, terminal
	t.Cleanup(func() {
		os.Stdin, os.Stdout = stdin, stdout
		_ = terminal.Close()
		_ = master.Close()
	})
	root, folder := seatInFolderOfAnotherQueue(t)
	// own sits in the folder that holds the seat's base, so it selects the
	// seat's own queue.
	own := filepath.Join(filepath.Dir(folder), "own")
	if err := os.MkdirAll(own, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nif [ \"$1\" = --version ]; then printf 'codex-cli 0.164.0\\n'; else exit 1; fi\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	prewarmExecutableForTest(t, bin)
	repo := gitFolderWithItsOwnQueue(t, filepath.Dir(folder))
	// link sits in the seat's own base and points into a subfolder of the
	// folder of another queue.
	sub, link := filepath.Join(folder, "sub"), filepath.Join(own, "link")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sub, link); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("exec sentinel")
	oldExec := coopExecProcess
	t.Cleanup(func() { coopExecProcess = oldExec })
	coopExecProcess = func(string, []string, []string) error { return sentinel }
	for _, tc := range []struct {
		name, start string
		cd          []string
		// want is the warning line, or "" for none.
		want string
	}{
		{"from the folder of another queue with -C to the seat's own base", folder, []string{"-C", own}, ""},
		{"from the seat's own base with --cd to the folder of another queue", own, []string{"--cd=" + folder},
			folderWarning(folder, root, filepath.Join(folder, ".agent-mail", "collab"), filepath.Join(folder, ".amqrc"))},
		{"from the seat's own base with -C to a Git repository of another queue without .amqrc", own, []string{"-C", repo},
			folderWarning(repo, root, filepath.Join(repo, ".agent-mail", "collab"), "")},
		// Review finding on #3080: Codex reads the attached -CDIR as -C DIR,
		// and a -C link works in the folder it points to. The line names
		// that folder.
		{"from the seat's own base with an attached -C to the folder of another queue", own, []string{"-C" + folder},
			folderWarning(folder, root, filepath.Join(folder, ".agent-mail", "collab"), filepath.Join(folder, ".amqrc"))},
		{"from the seat's own base with -C to a link into a subfolder of another queue", own, []string{"-C", link},
			folderWarning(sub, root, filepath.Join(folder, ".agent-mail", "collab"), filepath.Join(folder, ".amqrc"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(tc.start)
			var runErr error
			stderr := captureWakeStderr(t, func() {
				runErr = runCoopExec(append([]string{"--root", root, "--me", "codex", "--no-wake", "--named=false", bin}, tc.cd...))
			})
			if !errors.Is(runErr, sentinel) {
				t.Fatalf("coop exec error = %v, want exec sentinel; stderr = %q", runErr, stderr)
			}
			lines := strings.Count(stderr, "amq commands typed")
			if tc.want != "" && (lines != 1 || !strings.Contains(stderr, tc.want)) || tc.want == "" && lines != 0 {
				t.Fatalf("folder lines = %d, want %q; stderr = %q", lines, tc.want, stderr)
			}
		})
	}
}

// Review finding on #3080: Codex reads the attached -CDIR as -C DIR. AMQ
// reads it as the folder where Codex works, and as a -C that makes the
// resume mode current.
func TestCodexAttachedCdIsTheFolderWhereCodexWorks(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		dir  string
		cd   bool
	}{
		{"-C DIR", []string{"-C", "/a"}, "/a", true},
		{"attached -CDIR", []string{"-C/a"}, "/a", true},
		{"attached relative -CDIR after resume", []string{"resume", "x", "-Csub"}, "/work/sub", true},
		{"-C=DIR", []string{"-C=/a"}, "/a", true},
		{"--cd=DIR", []string{"--cd=/a"}, "/a", true},
		{"no -C", []string{"-c", "x=1"}, "/work", false},
		{"attached -CDIR after --", []string{"--", "-C/a"}, "/work", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if dir, cd := codexLaunchDir(tc.args, "/work"), codexArgsHaveCd(tc.args); dir != tc.dir || cd != tc.cd {
				t.Fatalf("launch dir %q, has -C %v; want %q, %v", dir, cd, tc.dir, tc.cd)
			}
		})
	}
}
