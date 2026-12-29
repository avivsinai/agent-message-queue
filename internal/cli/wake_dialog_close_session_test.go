//go:build darwin || linux

package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const (
	closeTestSession      = "01a165af-5f6d-7270-bb60-671490b46ea1"
	closeTestOtherSession = "01a165af-5f6d-7270-bb60-671490b46ea2"
	closeTestClaudeStop   = `{"session_id":"5b1c2d3e-0000-4000-8000-000000000001","hook_event_name":"Stop"}`
	closeTestClaudePrompt = `{"session_id":"5b1c2d3e-0000-4000-8000-000000000001","hook_event_name":"UserPromptSubmit","prompt":"hi"}`
	closeTestApproval     = `{"session_id":"` + closeTestSession + `","turn_id":"t-1","hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"touch x"}}`
)

func codexCloseTestInput(session, event string) string {
	return `{"session_id":"` + session + `","turn_id":"t-2","hook_event_name":"` + event + `"}`
}

func codexSessionStartInput(session, source string) string {
	return `{"session_id":"` + session + `","hook_event_name":"SessionStart","source":"` + source + `"}`
}

// closeTestSeat gives the claude and codex agents a mailbox and works from
// a plain folder, so only the close rules decide each row.
func closeTestSeat(t *testing.T) (root, dir string) {
	t.Helper()
	dir = t.TempDir()
	root = filepath.Join(dir, "root")
	for _, me := range []string{"claude", "codex"} {
		if err := os.MkdirAll(fsq.AgentBase(root, me), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	clearSendMailboxTestEnv(t)
	t.Setenv(envRoot, root)
	t.Chdir(dir)
	return root, dir
}

// openCloseTestMarker starts the row with no marker, then with the marker
// opened as production opens it: a Codex approval through the Codex hook, or
// a launch's Startup marker.
func openCloseTestMarker(t *testing.T, root, me, approval string) {
	t.Helper()
	t.Setenv(envMe, me)
	_ = os.RemoveAll(filepath.Join(fsq.AgentBase(root, me), wakeDialogFileName))
	if approval != "" {
		runCloseTestHook(t, []string{"--harness", "codex", "open"}, approval)
	} else {
		marker, _ := startupDialogMarkerDecision(me, root, startupTrustPending, me != launch.CodexProvider)
		marker, err := bindStartupSignalMarker(marker, true, me, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := captureEnvOutput(t, func() error { return publishStartupDialogMarker(root, me, marker, true, me) }); err != nil {
			t.Fatal(err)
		}
	}
	if !closeTestHeld(root, me) {
		t.Fatal("setup wrote no marker")
	}
}

func runCloseTestHook(t *testing.T, args []string, input string) {
	t.Helper()
	if _, _, err := captureEnvOutput(t, func() error { return runWakeDialog(args, strings.NewReader(input)) }); err != nil {
		t.Fatal(err)
	}
}

func closeTestHeld(root, me string) bool {
	_, err := os.Lstat(filepath.Join(fsq.AgentBase(root, me), wakeDialogFileName))
	return err == nil
}

// A hook closes a marker of its own harness, and a Codex hook closes a Codex
// approval of its own session, so the seat's doorbell waits while that
// approval or Startup screen shows. A SessionStart from startup or resume
// and a close with empty input still end a marker that no hook will close.
func TestDialogCloseKeepsMarkersOfAnotherSessionOrHarness(t *testing.T) {
	root, _ := closeTestSeat(t)
	childApproval := strings.Replace(closeTestApproval, `"turn_id"`, `"agent_id":"child-1","agent_type":"worker","turn_id"`, 1)
	noSession := strings.Replace(closeTestApproval, `"session_id":"`+closeTestSession+`",`, "", 1)
	codexClose := []string{"--harness", "codex", "close"}
	for _, tc := range []struct {
		name, me, approval string
		args               []string
		input              string
		kept               bool
		// noHost opens the approval with no readable process chain, so
		// its marker records no host.
		noHost bool
	}{
		{"codex Stop of another session keeps an approval", "codex", closeTestApproval, codexClose, codexCloseTestInput(closeTestOtherSession, "Stop"), true, false},
		{"claude Stop keeps a codex approval", "codex", closeTestApproval, []string{"close"}, closeTestClaudeStop, true, false},
		{"claude prompt keeps a codex Startup marker", "codex", "", []string{"submit"}, closeTestClaudePrompt, true, false},
		{"codex Stop keeps a claude Startup marker", "claude", "", codexClose, codexCloseTestInput(closeTestOtherSession, "Stop"), true, false},
		{"codex Stop of the same session closes an approval", "codex", closeTestApproval, codexClose, codexCloseTestInput(closeTestSession, "Stop"), false, false},
		{"main Stop closes a subagent approval", "codex", childApproval, codexClose, codexCloseTestInput(closeTestSession, "Stop"), false, false},
		{"codex Stop closes an approval with no session", "codex", noSession, codexClose, codexCloseTestInput(closeTestOtherSession, "Stop"), false, false},
		{"SessionStart from startup of a new session closes a stale approval", "codex", closeTestApproval, codexClose, codexSessionStartInput(closeTestOtherSession, "startup"), false, false},
		{"SessionStart from resume of another session closes a stale approval", "codex", closeTestApproval, codexClose, codexSessionStartInput(closeTestOtherSession, "resume"), false, false},
		{"SessionStart with no source of another session closes a stale approval", "codex", closeTestApproval, codexClose, codexCloseTestInput(closeTestOtherSession, "SessionStart"), false, false},
		{"SessionStart from clear of another session keeps an approval", "codex", closeTestApproval, codexClose, codexSessionStartInput(closeTestOtherSession, "clear"), true, false},
		{"SessionStart from compact of another session keeps an approval", "codex", closeTestApproval, codexClose, codexSessionStartInput(closeTestOtherSession, "compact"), true, false},
		{"SessionStart from fork of another session keeps an approval", "codex", closeTestApproval, codexClose, codexSessionStartInput(closeTestOtherSession, "fork"), true, false},
		{"claude prompt closes a claude Startup marker", "claude", "", []string{"submit"}, closeTestClaudePrompt, false, false},
		{"a close with empty input closes a codex approval", "codex", closeTestApproval, []string{"close"}, "", false, false},
		{"a codex close with empty input closes an approval", "codex", closeTestApproval, codexClose, "", false, false},
		{"a close with empty input closes a codex Startup marker", "codex", "", []string{"close"}, "", false, false},
		// Review finding on #3081: a Codex approval marker with no recorded
		// host has no process for the wake to watch, so any stop, prompt or
		// session event closes it, from Claude Code and Cursor too.
		{"codex Stop of another session closes an approval with no host", "codex", closeTestApproval, codexClose, codexCloseTestInput(closeTestOtherSession, "Stop"), false, true},
		{"claude Stop closes a codex approval with no host", "codex", closeTestApproval, []string{"close"}, closeTestClaudeStop, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.noHost {
				ancestors := wakeDialogAncestors
				wakeDialogAncestors = func() []launch.HolderIdentity { return nil }
				t.Cleanup(func() { wakeDialogAncestors = ancestors })
			}
			openCloseTestMarker(t, root, tc.me, tc.approval)
			runCloseTestHook(t, tc.args, tc.input)
			if got := closeTestHeld(root, tc.me); got != tc.kept {
				t.Fatalf("marker kept = %v, want %v", got, tc.kept)
			}
		})
	}
}

// The installed Stop hooks, run by /bin/sh as the harness runs them, close a
// Codex approval only from the session that opened it.
func TestInstalledStopHooksCloseOnlyTheirOwnSessionsApproval(t *testing.T) {
	root, dir := closeTestSeat(t)
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	store, err := codexDialogStore()
	if err != nil {
		t.Fatal(err)
	}
	commands := map[string]string{}
	for _, hook := range codexDialogHooks(bin, store) {
		commands["codex "+hook.Event] = hook.Command
	}
	for _, hook := range dialogguard.ClaudeHooks(bin, []string{"Stop"}) {
		commands["claude "+hook.Event] = hook.Command
	}
	for _, tc := range []struct {
		name, hook, input string
		kept              bool
	}{
		{"codex Stop of another session", "codex Stop", codexCloseTestInput(closeTestOtherSession, "Stop"), true},
		{"claude Stop", "claude Stop", closeTestClaudeStop, true},
		{"codex Stop of the same session", "codex Stop", codexCloseTestInput(closeTestSession, "Stop"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			openCloseTestMarker(t, root, "codex", closeTestApproval)
			cmd := exec.Command("/bin/sh", "-c", commands[tc.hook])
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), cliHelperEnv+"=1", "AMQ_NO_UPDATE_CHECK=1")
			cmd.Stdin = strings.NewReader(tc.input)
			if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
				t.Fatalf("hook: err=%v output=%q", err, out)
			}
			if got := closeTestHeld(root, "codex"); got != tc.kept {
				t.Fatalf("marker kept = %v, want %v", got, tc.kept)
			}
		})
	}
}

// A Claude Code close keeps a pi bridge marker. No dialog hook is installed
// for pi, so the wake reads a pi marker older than 10 minutes as closed: a
// kept marker that pi left still ends.
func TestKeptPiMarkerEndsAfterTenMinutes(t *testing.T) {
	root, _ := closeTestSeat(t)
	t.Setenv(envMe, "claude")
	path := filepath.Join(fsq.AgentBase(root, "claude"), wakeDialogFileName)
	for _, tc := range []struct {
		name  string
		age   time.Duration
		state wakeDialogState
	}{
		{"fresh marker holds", 0, wakeDialogOpen},
		{"marker older than 10 minutes reads as closed", wakeDialogQuietHold + time.Minute, wakeDialogClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opened := time.Now().Add(-tc.age)
			raw, err := json.Marshal(wakeDialogMarker{Schema: 1, Event: "ui_prompt", Harness: harness.Pi, Kind: "select", PID: os.Getpid(),
				PromptID: "01234567-89ab-cdef-0123-456789abcdef", OpenedAt: opened.UTC().Format(time.RFC3339)})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
			// The wake ages a marker by its file time.
			if err := os.Chtimes(path, opened, opened); err != nil {
				t.Fatal(err)
			}
			runCloseTestHook(t, []string{"close"}, closeTestClaudeStop)
			if !closeTestHeld(root, "claude") {
				t.Fatal("a Claude Code Stop removed the pi marker")
			}
			agentDir, err := openExistingWakeAgentDir(root, "claude")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = agentDir.Close() }()
			if state, err := wakeDialogSourceLoggingInDir(agentDir, "claude", t.Logf)(time.Now()); err != nil || state != tc.state {
				t.Fatalf("wake reads %v (err %v), want %v", state, err, tc.state)
			}
		})
	}
}

// A Claude Code close keeps an agy or Grok relay marker while its prompt is
// open.
// The marker records the relay process, so the wake releases a marker that
// a killed relay left.
func TestAgyRelayMarkerEndsWithItsRelay(t *testing.T) {
	root, _ := closeTestSeat(t)
	t.Setenv(envMe, "claude")
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(fsq.AgentBase(root, "claude"), wakeDialogFileName)
	for _, relay := range []osc7501Harness{agyStatus, grokStatus} {
		for _, tc := range []struct {
			name            string
			relayGone, kept bool
		}{
			{"kept while the relay runs", false, true},
			{"released once the relay is gone", true, false},
		} {
			t.Run(relay.name+" "+tc.name, func(t *testing.T) {
				sink, err := newOSC7501Sink(root, "claude", relay, nil)
				if err != nil {
					t.Fatal(err)
				}
				sink.onState("blocked", "permission", "")
				_ = sink.agentDir.Close() // a killed relay never clears its marker
				runCloseTestHook(t, []string{"close"}, closeTestClaudeStop)
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("a Claude Code Stop removed the %s marker: %v", relay.name, err)
				}
				var marker wakeDialogMarker
				if json.Unmarshal(raw, &marker) != nil || marker.Host == nil || *marker.Host != self {
					t.Fatalf("the marker's host is %v, want the relay process %v", marker.Host, self)
				}
				if tc.relayGone {
					marker.Host.PID = 99999999 // no such process
					if raw, err = json.Marshal(marker); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				agentDir, err := openExistingWakeAgentDir(root, "claude")
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = agentDir.Close() }()
				if _, err := wakeDialogSourceLoggingInDir(agentDir, "claude", t.Logf)(time.Now()); err != nil {
					t.Fatal(err)
				}
				if got := closeTestHeld(root, "claude"); got != tc.kept {
					t.Fatalf("marker kept = %v, want %v", got, tc.kept)
				}
			})
		}
	}
}

// A Codex approval marker records the Codex process that ran the hook, the
// parent of the hook's shell. The wake releases the marker once that process
// is gone, also when the seat next runs another harness. The installed open
// hook runs under /bin/sh; this test process, or a shell that exits, stands
// in for Codex.
func TestCodexApprovalMarkerEndsWithItsCodexProcess(t *testing.T) {
	root, dir := closeTestSeat(t)
	t.Setenv(envMe, "codex")
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	store, err := codexDialogStore()
	if err != nil {
		t.Fatal(err)
	}
	open := ""
	for _, hook := range codexDialogHooks(bin, store) {
		if hook.Event == "PermissionRequest" {
			open = hook.Command
		}
	}
	for _, tc := range []struct {
		name, script string
		kept         bool
	}{
		{"while the Codex process runs", open, true},
		// The trailing true keeps the outer shell from replacing itself
		// with the hook's shell.
		{"after the Codex process exits", `/bin/sh -c "$CODEX_HOOK"; true`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.RemoveAll(filepath.Join(fsq.AgentBase(root, "codex"), wakeDialogFileName))
			cmd := exec.Command("/bin/sh", "-c", tc.script)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), cliHelperEnv+"=1", "AMQ_NO_UPDATE_CHECK=1", "CODEX_HOOK="+open)
			cmd.Stdin = strings.NewReader(closeTestApproval)
			if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
				t.Fatalf("hook: err=%v output=%q", err, out)
			}
			runCloseTestHook(t, []string{"close"}, closeTestClaudeStop)
			if !closeTestHeld(root, "codex") {
				t.Fatal("no marker after the open hook and a Claude Code Stop")
			}
			agentDir, err := openExistingWakeAgentDir(root, "codex")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = agentDir.Close() }()
			if _, err := wakeDialogSourceLoggingInDir(agentDir, "codex", t.Logf)(time.Now()); err != nil {
				t.Fatal(err)
			}
			if got := closeTestHeld(root, "codex"); got != tc.kept {
				t.Fatalf("marker kept = %v, want %v", got, tc.kept)
			}
		})
	}
}

// Review finding on #3081: a Codex approval keeps its marker while its host
// runs, and a Codex daemon outlives the seat's terminal. A launch of another
// known harness in the seat removes the approval marker. A Codex launch
// keeps it, because a resume can show the same prompt again.
func TestLaunchOfAnotherHarnessRemovesACodexApproval(t *testing.T) {
	h, _, _, marker := newCodexTrustDialogHarness(t)
	t.Setenv(envRoot, h.root)
	t.Setenv(envMe, "codex")
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	oldExec := coopExecProcess
	coopExecProcess = func(string, []string, []string) error { return nil }
	t.Cleanup(func() { coopExecProcess = oldExec })
	for _, tc := range []struct {
		name, binary string
		// alias declares the binary's name as a build of Codex in
		// ~/.amq/harnesses.json.
		alias, kept bool
	}{
		{"a Claude Code launch removes it", fakeVersionBinaryForTest(t, "claude", "2.1.0 (Claude Code)"), false, false},
		{"a Codex launch keeps it", fakeCodexForTest(t, t.TempDir(), "0.178.0", emptyCodexHooksForTest(), `{"id":3,"result":{"requirements":null}}`, ""), false, true},
		// Review finding on #3081: the launch decides by the harness that AMQ
		// resolves, so a Codex under a declared name keeps the marker, and so
		// does a program that AMQ does not know, which may run Codex.
		{"a Codex launch under a declared name keeps it", fakeVersionBinaryForTest(t, "work-codex", "codex-cli 0.178.0"), true, true},
		{"a launch of a program AMQ does not know keeps it", fakeVersionBinaryForTest(t, "my-wrapper", "1.0.0"), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.alias {
				home := t.TempDir()
				t.Setenv("HOME", home)
				if err := os.Mkdir(filepath.Join(home, ".amq"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(home, ".amq", "harnesses.json"), []byte(`{"aliases":{"work-codex":"codex"}}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_ = os.Remove(marker)
			runCloseTestHook(t, []string{"--harness", "codex", "open"}, closeTestApproval)
			raw, err := os.ReadFile(marker)
			var opened wakeDialogMarker
			if err != nil || json.Unmarshal(raw, &opened) != nil || opened.Host == nil {
				t.Fatalf("approval marker %q, %v; want one with a host", raw, err)
			}
			if state, _ := launch.InspectHolder(*opened.Host); state == launch.LeaseStale {
				t.Fatalf("the approval's host %v is gone, want a live one", opened.Host)
			}
			session, root := "", h.root
			c := &coopExecRun{
				rootFlag: &root, sessionFlag: &session,
				root: h.root, agentHandle: "codex", binaryPath: tc.binary, cmdName: tc.binary,
				baseEnv: os.Environ(), wakeOwned: true, invocation: harness.ResolveInvocation(tc.binary, nil),
				cleanupWakeHelper: func(bool) error { return nil },
			}
			if _, _, err := captureEnvOutput(t, c.classifyHarness); err != nil {
				t.Fatal(err)
			}
			if tc.alias && c.invocation.Harness != harness.Codex {
				t.Fatalf("the declared name resolves to %q, want codex", c.invocation.Harness)
			}
			if _, _, err := captureEnvOutput(t, c.execAgent); err == nil || !strings.Contains(err.Error(), "exec returned without replacing process") {
				t.Fatalf("launch error = %v, want the fake exec boundary", err)
			}
			raw, err = os.ReadFile(marker)
			if kept := err == nil && json.Unmarshal(raw, &opened) == nil && opened.Event == "PermissionRequest"; kept != tc.kept {
				t.Fatalf("approval marker after the launch = %q, %v; want kept %v", raw, err, tc.kept)
			}
		})
	}
}
