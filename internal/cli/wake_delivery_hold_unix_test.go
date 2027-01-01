//go:build darwin || linux

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

// wq5p: the lead's wake held eight messages behind its child's Bash
// permission request. Neither the sender nor wake check named the hold.
func TestChildPermissionHoldNamesTheCauseToSenderAndOwner(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	clearSendMailboxTestEnv(t)
	home := installHeldSeatClaudeHooks(t)
	if err := runInit([]string{"--root", h.root, "--agents", "alice,codex"}); err != nil {
		t.Fatal(err)
	}
	host, err := launch.HolderOf(os.Getppid())
	if err != nil {
		t.Fatal(err)
	}
	h.now = time.Now()
	opened := h.now.Add(-12 * time.Minute)
	marker := wakeDialogMarker{Schema: 1, Event: "PermissionRequest", Tool: "Bash", SessionID: "main-session", AgentID: "areview-onecard", TranscriptPath: filepath.Join(home, "main-session.jsonl"), Host: &host, OpenedAt: opened.UTC().Format(time.RFC3339)}
	raw, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(fsq.AgentBase(h.root, "codex"), wakeDialogFileName)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, opened, opened); err != nil {
		t.Fatal(err)
	}
	setLiveTestWake(t, h, "typed-generation")
	// The sender has its own home, without the recipient's dialog hooks.
	senderHome := t.TempDir()
	t.Setenv("HOME", senderHome)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(senderHome, ".claude"))
	line, err := captureStdout(t, func() error {
		return runSend([]string{"--root", h.root, "--me", "alice", "--to", "codex", "--body", "please review", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var sent struct{ Held []string }
	if err := json.Unmarshal([]byte(line), &sent); err != nil {
		t.Fatal(err)
	}
	if len(sent.Held) != 1 || !strings.Contains(sent.Held[0], "may be held") || !strings.Contains(sent.Held[0], "subagent (Bash)") || !strings.Contains(sent.Held[0], "12 min") || strings.Contains(sent.Held[0], "amq drain") {
		t.Errorf("sender hold = %v", sent.Held)
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	line, err = captureStdout(t, func() error { return runWakeCheck([]string{"--root", h.root, "--me", "codex", "--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	var check struct {
		Hold struct {
			Tool, Remedy string
			AgentID      string `json:"agent_id"`
		} `json:"delivery_hold"`
	}
	if err := json.Unmarshal([]byte(line), &check); err != nil {
		t.Fatal(err)
	}
	if check.Hold.AgentID != marker.AgentID || check.Hold.Tool != "Bash" || !strings.HasSuffix(check.Hold.Remedy, wakeDrainRemedy(h.root, "codex").String()) {
		t.Errorf("wake check hold = %+v", check.Hold)
	}
	dir, err := openExistingWakeAgentDir(h.root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	h.cfg.dialogSource = wakeDialogSourceInDir(dir, "claude")
	h.cfg.dialogHoldReason = wakeDialogHoldReasonInDir(dir)
	h.cfg.settings.heldNotice = true
	var notice string
	h.cfg.desktopNotify = func(_, body string) error { notice = body; return nil }
	h.scan(h.cfg)
	if !strings.Contains(notice, "subagent (Bash)") || !strings.Contains(notice, "12 min") {
		t.Errorf("desktop notice = %q", notice)
	}
}

// Each harness emits its own lifecycle facts. The owner action must describe
// a release that this marker's writer can actually report.
func TestDialogHoldReleaseConditions(t *testing.T) {
	for _, tc := range []struct{ harness, event, kind, tool, wantKind, wantRelease string }{
		{"", "PermissionRequest", "", "Bash", "permission", "main session's next prompt"},
		{"", "PreToolUse", "", "AskUserQuestion", "tool_dialog", "matching tool result"},
		{"codex", "PermissionRequest", "", "Bash", "permission", "Codex, Claude Code or Cursor stop"},
		{"cursor", "preToolUse", "", "Shell", "turn", "matching turn stopping"},
		{"agy", "OSC7501", "working", "", "turn", "reporting done or idle"},
		{"agy", "OSC7501", "permission", "", "permission", "reporting done or idle"},
		{"agy", "OSC7501", "auth", "", "auth", "reporting done or idle"},
		{"grok", "OSC7501", "permission", "", "permission", "reporting that the prompt closed"},
		{"grok", "OSC7501", "question", "", "question", "reporting that the prompt closed"},
		{"grok", "OSC7501", "auth", "", "auth", "reporting that the prompt closed"},
		{"pi", "project_trust", "", "", "project_trust", "session starting"},
		{"pi", "ui_prompt", "select", "", "ui_prompt", "extension prompt returning"},
	} {
		t.Run(strings.Join([]string{tc.harness, tc.event, tc.kind}, "/"), func(t *testing.T) {
			m := wakeDialogMarker{Schema: 1, Harness: tc.harness, Event: tc.event, Kind: tc.kind, Tool: tc.tool}
			now := time.Now()
			h := describeDeliveryHold(m, wakeDialogOpen, now, now, "/queue", "worker")
			if h.Kind != tc.wantKind || !strings.Contains(h.Release, tc.wantRelease) {
				t.Fatalf("hold = %+v", h)
			}
		})
	}
}

// Review finding on #3081: the release text of a Codex approval names the
// events that close its marker, which depend on a recorded host, and the
// hand release with the seat's root and handle.
func TestCodexApprovalHoldNamesItsRelease(t *testing.T) {
	host := launch.HolderIdentity{PID: 4242}
	for _, tc := range []struct {
		name string
		host *launch.HolderIdentity
		want string
	}{
		{"with a host", &host, "The same Codex session stopping, being interrupted, taking its next prompt or ending, a Codex start or resume in this seat, the exit of the Codex process that asked"},
		{"with no host", nil, "Any Codex, Claude Code or Cursor stop, prompt or session event in this seat"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := wakeDialogMarker{Schema: 1, Harness: "codex", Event: "PermissionRequest", Tool: "Bash", Host: tc.host}
			now := time.Now()
			h := describeDeliveryHold(m, wakeDialogOpen, now, now, "/queue", "worker")
			if !strings.HasPrefix(h.Release, tc.want) || !strings.HasSuffix(h.Release, " To release it by hand, in a terminal with no AMQ session: amq wake dialog --root /queue --me worker close </dev/null") {
				t.Fatalf("release = %q", h.Release)
			}
		})
	}
}

func installHeldSeatClaudeHooks(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := claude.InstallCommandHooks(home, dialogguard.ClaudeHooks(bin, dialogguard.ClaudeEvents)); err != nil {
		t.Fatal(err)
	}
	return home
}

func setLiveTestWake(t *testing.T, h *wakeHoldHarness, generation string) {
	t.Helper()
	writeWakeLockForTest(t, h.root, h.cfg.me, wakeLock{PID: 4242, TTY: "/dev/ttys005", Started: time.Now().UTC().Format(time.RFC3339), ProcessStart: "12345", BootID: "11111111-1111-1111-1111-111111111111", Executable: "amq", WakeMode: wakeInjectModeRaw, Generation: generation})
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: true, StartToken: "12345", BootID: "11111111-1111-1111-1111-111111111111", Executable: "amq"}
	})
}

// The hold review found that the owner lost an aged, unnamed Startup and that
// missing marker fields left gaps in the description of corrupt and Startup holds.
func TestHeldMarkerWithMissingNames(t *testing.T) {
	installHeldSeatClaudeHooks(t)
	for _, tc := range []struct{ name, raw, identity, harness, text string }{
		{"missing harness reads the seat identity", `{"schema":1,"event":"Startup"}`, "claude", "claude", "Dialog: claude Startup, source main"},
		{"corrupt marker", `{`, "claude", "claude", "Dialog: claude, source unknown"},
		{"unknown startup harness", `{"schema":1,"event":"Startup"}`, "", "unknown", "a startup screen (harness unknown)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWakeHoldHarness(t, wakeHoldPolicy{})
			setLiveTestWake(t, h, "held-marker-generation")
			if tc.identity != "" {
				data, err := json.Marshal(agentidentity.New(h.cfg.me, tc.identity, "", time.Now()))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(agentidentity.Path(h.root, h.cfg.me), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(fsq.AgentBase(h.root, h.cfg.me), wakeDialogFileName)
			if err := os.WriteFile(path, []byte(tc.raw), 0600); err != nil {
				t.Fatal(err)
			}
			at := time.Now().Add(-12 * time.Minute)
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
			hold := inspectWakeHolds(h.root, h.cfg.me, time.Now(), recipientHoldView).delivery
			if hold == nil || hold.Harness != tc.harness {
				t.Fatalf("delivery_hold = %+v", hold)
			}
			out, err := captureStdout(t, func() error { return runWakeCheck([]string{"--root", h.root, "--me", h.cfg.me}) })
			if err != nil || !strings.Contains(out, tc.text) {
				t.Errorf("wanted %q in wake check: %v\n%s", tc.text, err, out)
			}
		})
	}
}

func TestWakeStartupHoldJSONIncludesMarkerKind(t *testing.T) {
	raw, err := json.Marshal(wakeStartupHoldStatus{Harness: harness.Codex, Kind: "resume-dir"})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["kind"] != "resume-dir" {
		t.Fatalf("startup hold kind = %#v, raw=%s", got["kind"], raw)
	}
}
