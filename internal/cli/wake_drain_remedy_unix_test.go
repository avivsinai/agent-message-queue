//go:build darwin || linux

package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// The review of the held startup notice (PR 3043) pasted the printed drain
// command in another folder, and it read and marked the mail of the queue there.
func TestPrintedDrainReadsTheHeldQueueFromAnotherFolder(t *testing.T) {
	for _, tc := range []struct{ name, marker, before string }{
		{"startup without evidence", `{"schema":1,"event":"Startup","harness":"codex","rollout_evidence":true,"launch":{}}`, "To read its mail now: "},
		{"startup without a hook", `{"schema":1,"event":"Startup","harness":"cursor"}`, "To read its mail now: "},
		{"open dialog", `{"schema":1,"event":"PermissionRequest","session_id":"main","tool_name":"Bash"}`, "To read the mail now: "},
		{"no waiter", `{"schema":1,"event":"PermissionRequest","session_id":"main","tool_name":"Bash"}`, "Read the mail now: "},
		{"uncertain hook delivery", "", "To read it: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installHeldSeatClaudeHooks(t)
			bin, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			if err := installCursorDialogHook(bin, false); err != nil {
				t.Fatal(err)
			}
			h := newWakeHoldHarness(t, wakeHoldPolicy{})
			pasted := filepath.Join(h.root, "other project")
			other := &wakeHoldHarness{t: t, root: filepath.Join(pasted, ".agent-mail"), now: h.now}
			h.root = filepath.Join(h.root, "owner's queue", ".agent-mail")
			for _, seat := range []*wakeHoldHarness{h, other} {
				if err := fsq.EnsureRootDirs(seat.root); err != nil {
					t.Fatal(err)
				}
				if err := fsq.EnsureAgentDirs(seat.root, "codex"); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(pasted, ".amqrc"), []byte(`{"root":".agent-mail"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			h.send("held-mail", "")
			other.send("other-mail", "")
			setLiveTestWake(t, h, "held-generation")

			dir := fsq.AgentBase(h.root, "codex")
			if tc.marker != "" {
				path := filepath.Join(dir, wakeDialogFileName)
				if err := os.WriteFile(path, []byte(tc.marker), 0o600); err != nil {
					t.Fatal(err)
				}
				opened := time.Now().Add(-12 * time.Minute)
				if err := os.Chtimes(path, opened, opened); err != nil {
					t.Fatal(err)
				}
			} else {
				info, err := os.Stat(filepath.Join(fsq.AgentInboxNew(h.root, "codex"), "held-mail.md"))
				if err != nil {
					t.Fatal(err)
				}
				id, ok := captureWakeFileIdentity(info)
				if !ok {
					t.Fatal("no inbox identity")
				}
				record := heldHookRecord{Schema: 1, Generation: "held-generation", Submitted: map[string]wakeFileIdentity{info.Name(): id}}
				if err := writeCoopHookState(filepath.Join(dir, heldHookFile), record); err != nil {
					t.Fatal(err)
				}
			}
			out, err := captureStdout(t, func() error { return runWakeCheck([]string{"--root", h.root, "--me", "codex"}) })
			if err != nil {
				t.Fatal(err)
			}
			_, command, found := strings.Cut(out, tc.before+"amq ")
			if !found {
				t.Fatalf("no %q in:\n%s", tc.before, out)
			}
			command, _, _ = strings.Cut(command, "\n")
			if strings.Contains(out, "'close-startup'.") {
				t.Fatalf("a period touches the close command:\n%s", out)
			}

			t.Chdir(pasted)
			words, err := exec.Command("/bin/sh", "-c", `printf '%s\n' `+command).Output()
			if err != nil {
				t.Fatalf("shell refused %q: %v", command, err)
			}
			read, err := captureStdout(t, func() error { return Run(strings.Split(strings.TrimSpace(string(words)), "\n"), "test") })
			if err != nil || !strings.Contains(read, "held-mail") || strings.Contains(read, "other-mail") {
				t.Fatalf("amq %s: %v\n%s", command, err, read)
			}
			if _, err := os.Stat(filepath.Join(fsq.AgentInboxNew(other.root, "codex"), "other-mail.md")); err != nil {
				t.Fatalf("the other queue lost its mail: %v", err)
			}
		})
	}
}
