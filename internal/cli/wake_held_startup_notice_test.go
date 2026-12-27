//go:build darwin || linux

package cli

// Purpose: a Startup marker shows only that a startup screen may be on
// screen. The held notice for every Startup marker the launch path writes
// must say what to do, stay true when no prompt shows, and name the exact
// queue root so the command works from any terminal. The test breaks if a
// Startup notice loses the command, the root or the handle, if a fit step
// is skipped or taken one rune early or late, if a notice passes the
// desktop or OSC 9 limit, or if a non-Startup notice changes.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/desktopnotice"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const (
	// heldNoticeOSC9Max is the most bytes Ghostty takes after "9;"; it drops
	// a longer OSC 9 notice whole.
	heldNoticeOSC9Max = 2048
	// heldNoticeCommandCeiling is the most runes of root and handle for which
	// a Startup notice keeps its command whole within the desktop limit.
	heldNoticeCommandCeiling = 130
)

// heldNoticeForTest shows the held notice through presentWakeDialogHold with
// the agent's real marker reader, checks that the OSC 9 notice carries the
// same text within both limits, and returns the desktop notice body. A root
// past the command ceiling may pass the desktop limit by design.
func heldNoticeForTest(t *testing.T, root, handle string, pending int, now time.Time) (body string) {
	t.Helper()
	agentDir, err := openWakeAgentDir(root, handle)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agentDir.Close() })
	var out strings.Builder
	address := handle + "@demo:s1"
	cfg := &wakeConfig{
		me: handle, root: root, humanAddress: address,
		settings:         wakeSettings{heldNotice: true},
		doorbellNow:      func() time.Time { return now },
		dialogHoldReason: wakeDialogHoldReasonInDir(agentDir),
		attentionIsTTY:   func() bool { return true },
		attentionEnv:     func(k string) string { return map[string]string{"TERM_PROGRAM": "ghostty"}[k] },
		attentionWrite:   func(data []byte) (int, error) { return out.Write(data) },
	}
	notices := 0
	cfg.desktopNotify = func(title, desktopBody string) error {
		notices++
		if title != "AMQ: "+address {
			t.Errorf("desktop title = %q", title)
		}
		body = desktopBody
		return nil
	}
	if err := presentWakeDialogHold(cfg, peerWakeNotification("agent input is unchanged").output, pending, cfg.dialogHoldCause(), false); err != nil {
		t.Fatal(err)
	}
	if notices != 1 {
		t.Fatalf("desktop notices = %d, want 1", notices)
	}
	osc9 := "AMQ: " + address + " - " + body
	if !strings.Contains(out.String(), "\x1b]9;"+osc9+"\a") {
		t.Fatalf("terminal = %q, want the OSC 9 notice %q", out.String(), osc9)
	}
	if n := utf8.RuneCountInString(body); n > desktopnotice.MaxBody && utf8.RuneCountInString(root+handle) <= heldNoticeCommandCeiling {
		t.Fatalf("notice body has %d runes, over the desktop limit %d: %q", n, desktopnotice.MaxBody, body)
	}
	if len(osc9) >= heldNoticeOSC9Max {
		t.Fatalf("OSC 9 notice has %d bytes, Ghostty drops %d or more", len(osc9), heldNoticeOSC9Max)
	}
	return body
}

// heldNoticeRootForTest returns a new queue root.
func heldNoticeRootForTest(t *testing.T) string {
	t.Helper()
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	return root
}

// startupNoticeNowForTest makes handle's mailbox in root, writes marker
// through the launch path's marker writer, and returns a now 7 minutes after
// the marker opened, inside the quiet hold, so no dialog guard is needed.
func startupNoticeNowForTest(t *testing.T, root, handle string, marker wakeDialogMarker) time.Time {
	t.Helper()
	if err := fsq.EnsureAgentDirs(root, handle); err != nil {
		t.Fatal(err)
	}
	if err := syncStartupDialogMarkerState(root, handle, marker, true); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(fsq.AgentBase(root, handle), wakeDialogFileName))
	if err != nil {
		t.Fatal(err)
	}
	return info.ModTime().Add(7 * time.Minute)
}

func startupMarkerForTest(harnessName, kind string) wakeDialogMarker {
	return wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: harnessName, Cwd: "/work", Kind: kind}
}

func TestWakeHeldStartupNoticeSaysWhatToDo(t *testing.T) {
	clearSendMailboxTestEnv(t)
	for _, tc := range []struct {
		name   string
		marker wakeDialogMarker
	}{
		{"codex resume directory", startupMarkerForTest(launch.CodexProvider, wakeStartupKindResumeDir)},
		{"codex hook review", startupMarkerForTest(launch.CodexProvider, wakeStartupKindReview)},
		{"codex update prompt", startupMarkerForTest(launch.CodexProvider, wakeStartupKindUpdate)},
		{"claude trust", startupMarkerForTest(launch.ClaudeProvider, "")},
		{"claude native start", startupMarkerForTest(launch.ClaudeProvider, claudeNativeStartupKind)},
		{"pi trust", startupMarkerForTest(launch.PiProvider, "")},
		{"permission bypass screen", startupMarkerForTest("cursor", "bypass")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := heldNoticeRootForTest(t)
			body := heldNoticeForTest(t, root, "codex", 1, startupNoticeNowForTest(t, root, "codex", tc.marker))
			// The test root length differs by machine, so which fit step
			// applies does too; every step ends with the same command.
			prefix, suffix := "1 message waits. Mail waits behind ", " If no prompt shows, run amq wake check --me codex --root "+root+"."
			if !strings.HasPrefix(body, prefix) || !strings.HasSuffix(body, suffix) {
				t.Fatalf("held notice body =\n%q\nwant %q ... %q", body, prefix, suffix)
			}
		})
	}
}

// Each fit step at its exact limit, from the reason and notice body
// builders: a body of 240 runes, and one rune of root more takes the next
// step. Built roots of exact length keep the steps off the machine's paths.
func TestWakeHeldStartupNoticeFitsTheDesktopLimit(t *testing.T) {
	const description = "the codex startup screen (resume_dir) (7 min)"
	const (
		full        = "Mail waits behind " + description + ". Open the seat's terminal. "
		screen      = "Mail waits behind a startup screen. Open the seat's terminal. "
		commandOnly = "Mail waits behind a startup screen. "
	)
	for _, tc := range []struct {
		name       string
		rootLength int
		want       string
		runes      int
	}{
		{"the full reason fills the body", 70, full, 240},
		{"one rune more names a startup screen", 71, screen, 212},
		{"the shorter reason fills the body", 99, screen, 240},
		{"one rune more drops the open-the-terminal step", 100, commandOnly, 215},
		{"a long root", 120, commandOnly, 235},
		{"the command alone fills the body", 125, commandOnly, 240},
		{"past the ceiling the command stays whole", 126, commandOnly, 241},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := "/" + strings.Repeat("r", tc.rootLength-1)
			_, body := wakeHumanHeldNotice("codex@demo:s1", 99999, wakeStartupHeldReason(description, root, "codex"))
			want := "99999 messages wait. " + tc.want + "If no prompt shows, run amq wake check --me codex --root " + root + "."
			if body != want || utf8.RuneCountInString(body) != tc.runes {
				t.Fatalf("held notice body (%d runes) =\n%q\nwant (%d runes)\n%q", utf8.RuneCountInString(body), body, tc.runes, want)
			}
		})
	}
}

// A dialog hold that is not a Startup marker keeps its notice.
func TestWakeHeldDialogNoticeIsUnchanged(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := heldNoticeRootForTest(t)
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMe, "codex")
	t.Setenv(envRoot, root)
	if err := runWakeDialog([]string{"open"}, strings.NewReader(`{"hook_event_name":"PreToolUse","session_id":"s1","transcript_path":"/nonexistent/amq-test/session.jsonl","tool_name":"AskUserQuestion","tool_use_id":"toolu_1","tool_input":{"questions":[]}}`)); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(fsq.AgentBase(root, "codex"), wakeDialogFileName, wakeDialogEntryName("s1", "", "toolu_1")))
	if err != nil {
		t.Fatal(err)
	}
	body := heldNoticeForTest(t, root, "codex", 1, info.ModTime().Add(7*time.Minute))
	if want := "1 message waits. Mail waits behind a Claude Code dialog (AskUserQuestion) (7 min)"; body != want {
		t.Fatalf("held notice body = %q, want %q", body, want)
	}
}
