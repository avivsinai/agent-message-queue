package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

// An omitted status intent keeps the legacy wake header but asks the sender
// to choose; an explicit choice and other kinds stay silent.
func TestSendStatusAsksForNotifyWithoutChangingJSON(t *testing.T) {
	for _, tc := range []struct {
		name, kind, notify string
		silent             bool
		wantWarning        bool
	}{
		{name: "omitted", wantWarning: true},
		{name: "silent omitted", silent: true, wantWarning: true},
		{name: "wake", notify: format.NotifyWake},
		{name: "passive", notify: format.NotifyPassive},
		{name: "other kind", kind: format.KindTodo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, agent := range []string{"alice", "bob"} {
				if err := fsq.EnsureAgentDirs(root, agent); err != nil {
					t.Fatal(err)
				}
			}
			configureSendTestRoot(t, root, "alice", "bob")
			kind := tc.kind
			if kind == "" {
				kind = format.KindStatus
			}
			args := []string{"--root", root, "--me", "alice", "--to", "bob", "--kind", kind, "--body", "progress", "--json"}
			if tc.notify != "" {
				args = append(args, "--notify", tc.notify)
			}
			stdout, stderr, runErr := captureEnvOutput(t, func() error {
				if tc.silent {
					return reportOutgoing(outgoingMessage{kind: format.KindStatus, silent: true}, outgoingOutcome{}, nil)
				}
				return runSend(args)
			})
			if runErr != nil {
				t.Fatal(runErr)
			}
			want := ""
			if tc.wantWarning {
				want = statusNotifyWarning + "\n"
			}
			if stderr != want {
				t.Fatalf("stderr = %q, want %q", stderr, want)
			}
			var result map[string]any
			if tc.silent {
				if stdout != "" {
					t.Fatalf("silent stdout = %q, want empty", stdout)
				}
				return
			}
			if err := json.Unmarshal([]byte(stdout), &result); err != nil {
				t.Fatalf("JSON stdout = %q: %v", stdout, err)
			}
			entries, err := os.ReadDir(fsq.AgentInboxNew(root, "bob"))
			if err != nil || len(entries) != 1 {
				t.Fatalf("inbox entries = %d, err = %v", len(entries), err)
			}
			message, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "bob"), entries[0].Name()))
			if err != nil {
				t.Fatal(err)
			}
			if message.Header.Notify != tc.notify {
				t.Fatalf("notify = %q, want legacy header %q", message.Header.Notify, tc.notify)
			}
		})
	}
}

func TestSendStatusWarningFailureDoesNotHideDelivery(t *testing.T) {
	root := t.TempDir()
	for _, agent := range []string{"alice", "bob"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	configureSendTestRoot(t, root, "alice", "bob")
	stdout, stderr, err := captureEnvOutput(t, func() error {
		closed, err := os.OpenFile(os.DevNull, os.O_RDONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := closed.Close(); err != nil {
			t.Fatal(err)
		}
		oldStderr := os.Stderr
		os.Stderr = closed
		t.Cleanup(func() { os.Stderr = oldStderr })
		return runSend([]string{"--root", root, "--me", "alice", "--to", "bob", "--kind", "status", "--body", "progress", "--json"})
	})
	if err != nil {
		t.Fatalf("send failed after the warning write failed: %v; stderr=%q", err, stderr)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(stdout), &result); err != nil || result["id"] == "" {
		t.Fatalf("JSON result = %q, id = %v, err = %v", stdout, result["id"], err)
	}
}

func TestSendRootOnlyJSONUsesRootBasenameAsSession(t *testing.T) {
	root := filepath.Join(t.TempDir(), "custom-root", "clitest")
	for _, agent := range []string{"lead", "qa"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatalf("EnsureAgentDirs: %v", err)
		}
	}
	configureSendTestRoot(t, root, "lead", "qa")

	output := runSendJSONForTest(t, "--root", root, "--me", "lead", "--to", "qa", "--subject", "x", "--body", "y", "--json")
	if got := output["session"]; got != "clitest" {
		t.Fatalf("session = %v, want clitest", got)
	}
	if got := output["root"]; got != root {
		t.Fatalf("root = %v, want %s", got, root)
	}
}

func assertNoOwnerOutboxMessages(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(fsq.AgentOutboxSent(root, reservedHumanHandle))
	if err != nil || len(entries) != 0 {
		t.Fatalf("owner outbox entries = %d, err=%v; want none", len(entries), err)
	}
}

func TestSendOwnerHandleNeedsAnUnpinnedTerminal(t *testing.T) {
	for _, tc := range []struct {
		name, actor, wantText string
		ignorePin             bool
		wantRefusal           bool
	}{
		{name: "plain terminal"},
		{name: "blank terminal pin refuses", actor: "   ", wantRefusal: true, wantText: "malformed AM_ME"},
		{name: "owner terminal", actor: reservedHumanHandle},
		{name: "seat terminal", actor: "alpha", wantRefusal: true},
		{name: "malformed seat pin fails closed", actor: "Alpha", wantRefusal: true, wantText: "malformed AM_ME"},
		{name: "session pin override does not bypass", actor: "alpha", ignorePin: true, wantRefusal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearSendMailboxTestEnv(t)
			root := t.TempDir()
			if err := runInit([]string{"--root", root, "--agents", "alpha," + reservedHumanHandle}); err != nil {
				t.Fatal(err)
			}
			t.Setenv(envRoot, root)
			if tc.actor == "" {
				setOptionalEnv(t, envMe, "", false)
			} else {
				t.Setenv(envMe, tc.actor)
			}
			args := []string{"--root", root, "--me", reservedHumanHandle, "--to", "alpha", "--body", "Owner update"}
			if tc.ignorePin {
				args = append(args, "--ignore-session-pin")
			}
			err := runSend(args)
			if tc.wantRefusal {
				wantText := tc.wantText
				if wantText == "" {
					wantText = "unpinned owner terminal"
				}
				if err == nil || GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), wantText) {
					t.Fatalf("send error = %v (exit %d), want owner-seat context mismatch containing %q", err, GetExitCode(err), wantText)
				}
				assertNoOwnerOutboxMessages(t, root)
				return
			}
			if err != nil {
				t.Fatalf("owner send failed: %v", err)
			}
		})
	}
}

func TestSendOwnerProofRejectsBlankRootPin(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := t.TempDir()
	if err := runInit([]string{"--root", root, "--agents", "alpha," + reservedHumanHandle}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envRoot, "")
	setOptionalEnv(t, envMe, "", false)
	err := runSend([]string{"--root", root, "--me", reservedHumanHandle, "--to", "alpha", "--body", "Owner update"})
	if err == nil || GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), "nonempty AM_ROOT") {
		t.Fatalf("blank-root send error = %v (exit %d)", err, GetExitCode(err))
	}
	assertNoOwnerOutboxMessages(t, root)
}

func ownerProofAgentMarkers() []string {
	return []string{sessionguard.ClaudeSessionEnv, sessionguard.ClaudeHostSessionEnv, sessionguard.ClaudeEnv, sessionguard.ClaudeChildSessionEnv, sessionguard.AIAgentEnv, sessionguard.CodexThreadEnv, sessionguard.PiSessionEnv, sessionguard.ManagedSessionEnv}
}

func TestSendOwnerProofRejectsAgentSession(t *testing.T) {
	for _, marker := range ownerProofAgentMarkers() {
		t.Run(marker, func(t *testing.T) {
			clearSendMailboxTestEnv(t)
			root := t.TempDir()
			if err := runInit([]string{"--root", root, "--agents", "alpha," + reservedHumanHandle}); err != nil {
				t.Fatal(err)
			}
			t.Setenv(envRoot, root)
			setOptionalEnv(t, envMe, "", false)
			t.Setenv(marker, "plain-agent-session")
			err := runSend([]string{"--root", root, "--me", reservedHumanHandle, "--to", "alpha", "--body", "Owner update"})
			if err == nil || GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), "outside an agent session") {
				t.Fatalf("agent send error = %v (exit %d)", err, GetExitCode(err))
			}
			assertNoOwnerOutboxMessages(t, root)
		})
	}
}

func TestSendWaitTimeoutNamesDeliveryContextAndDoctor(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".agent-mail", "collab")
	for _, agent := range []string{"alice", "bob"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatalf("EnsureAgentDirs: %v", err)
		}
	}
	configureSendTestRoot(t, root, "alice", "bob")
	for _, key := range []string{envRoot, envBaseRoot, envSession} {
		setOptionalEnv(t, key, "", false)
	}

	_, _, err := captureEnvOutput(t, func() error {
		return runSend([]string{
			"--root", root,
			"--me", "alice",
			"--to", "bob",
			"--body", "timeout hint",
			"--wait-for", "drained",
			"--wait-timeout", "1ms",
		})
	})
	if err == nil || GetExitCode(err) != ExitTimeout {
		t.Fatalf("send wait should time out, got %v", err)
	}
	for _, want := range []string{root, "collab", "amq doctor --root", "--ops"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("timeout hint missing %q: %v", want, err)
		}
	}
}

// A question to the owner may carry its options in context.decision; send
// refuses a shape the board would not show and delivers a valid one.
func TestSendValidatesContextDecision(t *testing.T) {
	root := t.TempDir()
	for _, agent := range []string{"lead", "user"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatalf("EnsureAgentDirs: %v", err)
		}
	}
	configureSendTestRoot(t, root, "lead", "user")
	const valid = `{"decision":{"options":[{"label":"Opt-in"},{"label":"On by default"}],"recommended":"Opt-in","blocking":false}}`
	for _, tc := range []struct{ name, context, field string }{
		{"recommended not among the labels", strings.Replace(valid, `"recommended":"Opt-in"`, `"recommended":"Later"`, 1), "context.decision.recommended"},
		{"one option only", `{"decision":{"options":[{"label":"Opt-in"}]}}`, "context.decision.options"},
		{"label with a newline", strings.Replace(valid, `"Opt-in"},`, `"Opt\nin"},`, 1), "context.decision.options[0].label"},
		{"summary with a newline", `{"decision":{"options":[{"label":"On","summary":"a\nb"},{"label":"Off"}],"blocking":true}}`, "context.decision.options[0].summary"},
		// Pre-merge review of the Inbox: send accepted these labels, which
		// the board could not answer or told apart.
		{"label with a line separator", strings.Replace(valid, `"Opt-in"},`, `"Opt\u2028in"},`, 1), "context.decision.options[0].label"},
		{"label that starts with @", strings.Replace(valid, `"Opt-in"},`, `"@opt-in"},`, 1), "context.decision.options[0].label"},
		{"label with trailing space", strings.Replace(valid, `"Opt-in"},`, `"Opt-in "},`, 1), "context.decision.options[0].label"},
		{"duplicate label", strings.Replace(valid, `"On by default"`, `"Opt-in"`, 1), "context.decision.options[1].label"},
		{"labels equal but for case", strings.Replace(valid, `"On by default"`, `"opt-in"`, 1), "context.decision.options[1].label"},
		{"blocking null", strings.Replace(valid, `"blocking":false`, `"blocking":null`, 1), "context.decision.blocking"},
		{"valid", valid, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := runSend([]string{"--root", root, "--me", "lead", "--to", "user", "--kind", "question", "--subject", "guard", "--body", "Pick one.", "--context", tc.context})
			if tc.field == "" {
				if err != nil {
					t.Fatalf("valid decision refused: %v", err)
				}
				return
			}
			if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("err = %v (exit %d), want a usage error naming %s", err, GetExitCode(err), tc.field)
			}
		})
	}
}

// Triage facts use the same writer boundary as a decision: valid facts are
// delivered, and an invalid block is a usage error before delivery.
func TestSendValidatesContextTriage(t *testing.T) {
	root := t.TempDir()
	for _, agent := range []string{"lead", "user"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatalf("EnsureAgentDirs: %v", err)
		}
	}
	configureSendTestRoot(t, root, "lead", "user")
	for _, tc := range []struct{ name, context, field string }{
		{"valid", `{"triage":{"look_for":"Check the price first.","effort":"glance","links":[{"label":"Preview","url":"http://localhost:5173"}]}}`, ""},
		{"unknown effort", `{"triage":{"effort":"soon"}}`, "context.triage.effort"},
		{"script link", `{"triage":{"links":[{"label":"Preview","url":"javascript:alert(1)"}]}}`, "context.triage.links[0].url"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := runSend([]string{"--root", root, "--me", "lead", "--to", "user", "--kind", "question", "--subject", "triage", "--body", "Pick one.", "--context", tc.context})
			if tc.field == "" {
				if err != nil {
					t.Fatalf("valid triage refused: %v", err)
				}
				return
			}
			if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("err = %v (exit %d), want a usage error naming %s", err, GetExitCode(err), tc.field)
			}
		})
	}
}

// A duplicate key on the write is refused with the same shape as every
// other context refusal: the full path and the usage exit code.
func TestSendRefusesDuplicateContextKeyWithFullPath(t *testing.T) {
	root := t.TempDir()
	for _, agent := range []string{"lead", "user"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatalf("EnsureAgentDirs: %v", err)
		}
	}
	configureSendTestRoot(t, root, "lead", "user")
	err := runSend([]string{"--root", root, "--me", "lead", "--to", "user", "--kind", "question", "--subject", "guard", "--body", "Pick one.",
		"--context", `{"decision":{"options":[{"label":"On","label":"Off"}]}}`})
	if GetExitCode(err) != ExitUsage {
		t.Fatalf("exit = %d (%v), want usage (2)", GetExitCode(err), err)
	}
	if !strings.Contains(err.Error(), "context.decision.options[0].label") {
		t.Fatalf("err = %v, want the full path context.decision.options[0].label", err)
	}
}
