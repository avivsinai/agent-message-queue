//go:build darwin || linux

package cli

// Purpose: a Startup marker shows only that a startup screen may be on
// screen. Its held notice must say what to do, and stay true when no prompt
// shows. The test breaks if a Startup notice loses that step, or if the
// desktop and terminal notices stop carrying the same text.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestWakeHeldStartupNoticeSaysWhatToDo(t *testing.T) {
	clearSendMailboxTestEnv(t)
	for _, tc := range []struct {
		name, harness, kind, want string
	}{
		{"codex resume directory", launch.CodexProvider, wakeStartupKindResumeDir,
			"1 message waits. Mail waits behind the codex startup screen (resume_dir) (7 min). Open the seat's terminal and answer the prompt. If none shows, tell the agent to run amq drain --include-body"},
		{"empty kind", launch.ClaudeProvider, "",
			"1 message waits. Mail waits behind the claude startup screen (7 min). Open the seat's terminal and answer the prompt. If none shows, tell the agent to run amq drain --include-body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := secureTempDirForTest(t)
			if err := fsq.EnsureRootDirs(root); err != nil {
				t.Fatal(err)
			}
			if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
				t.Fatal(err)
			}
			// The launch path's marker writer. The notice comes 7 minutes
			// later, inside the quiet hold, so no dialog guard is needed.
			marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: tc.harness, Cwd: "/work", Kind: tc.kind}
			if err := syncStartupDialogMarkerState(root, "codex", marker, true); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(filepath.Join(fsq.AgentBase(root, "codex"), wakeDialogFileName))
			if err != nil {
				t.Fatal(err)
			}
			now := info.ModTime().Add(7 * time.Minute)
			agentDir, err := openWakeAgentDir(root, "codex")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = agentDir.Close() })
			var terminal strings.Builder
			var bodies []string
			cfg := &wakeConfig{
				me: "codex", root: root, humanAddress: "codex@demo:s1",
				settings:         wakeSettings{heldNotice: true},
				doorbellNow:      func() time.Time { return now },
				dialogHoldReason: wakeDialogHoldReasonInDir(agentDir),
				attentionIsTTY:   func() bool { return true },
				attentionEnv:     func(k string) string { return map[string]string{"TERM_PROGRAM": "ghostty"}[k] },
				attentionWrite:   func(data []byte) (int, error) { return terminal.Write(data) },
				desktopNotify: func(_, body string) error {
					bodies = append(bodies, body)
					return nil
				},
			}
			if err := presentWakeDialogHold(cfg, peerWakeNotification("agent input is unchanged").output, 1, cfg.dialogHoldCause(), false); err != nil {
				t.Fatal(err)
			}
			if len(bodies) != 1 || bodies[0] != tc.want {
				t.Fatalf("desktop notices = %q, want %q", bodies, tc.want)
			}
			if osc9 := "\x1b]9;AMQ: codex@demo:s1 - " + tc.want + "\a"; !strings.Contains(terminal.String(), osc9) {
				t.Fatalf("terminal = %q, want the OSC 9 notice %q", terminal.String(), osc9)
			}
		})
	}
}
