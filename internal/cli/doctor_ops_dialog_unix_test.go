//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// The board's prompt wait reads the per-agent dialog object of doctor
// --ops: an open Claude Code permission marker reports state open with its
// opened_at and tool, and a seat with no marker under a guardless harness
// never reads none when nothing was measured.

func TestRunOpsChecksReportsDialogState(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1, Agents: []string{"alice"}}, true); err != nil {
		t.Fatal(err)
	}
	// The seat's identity names Claude Code, so its dialog state is measured.
	rec := agentidentity.New("alice", harness.Claude, "", time.Now())
	if err := os.WriteFile(agentidentity.Path(root, "alice"), func() []byte {
		data, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}(), 0o600); err != nil {
		t.Fatal(err)
	}
	// An open permission marker, fresh by the wake's classification.
	opened := time.Now().Add(-2 * time.Minute)
	raw, err := json.Marshal(wakeDialogMarker{Schema: 1, Event: "PermissionRequest", Tool: "Bash", SessionID: "s1", OpenedAt: opened.UTC().Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentBase(root, "alice"), wakeDialogFileName), append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(fsq.AgentBase(root, "alice"), wakeDialogFileName), opened, opened); err != nil {
		t.Fatal(err)
	}

	result := runOpsChecks(root, "test_source", false)
	if len(result.Agents) != 1 {
		t.Fatalf("agents = %+v, want alice only", result.Agents)
	}
	d := result.Agents[0].Dialog
	if d == nil {
		t.Fatal("alice has no dialog object")
	}
	if d.State != "open" || d.What != "Bash" || d.Harness != harness.Claude {
		t.Fatalf("dialog = %+v, want open with what Bash and harness claude", d)
	}
	if d.OpenedAt == "" || d.AgeSeconds == nil || *d.AgeSeconds < 0 {
		t.Fatalf("dialog = %+v, want opened_at and a non-negative age", d)
	}
}

// The rest of the state table, one row per ruling:
//   - a marker 3 hours old reads unconfirmed, not none (the marker still
//     exists, so the seat may still wait);
//   - a hostile what (an escape, a newline, 3000 characters) reads absent
//     in the JSON and says "a prompt" in the text row;
//   - a guardless Claude Code seat with no marker reads not_assessed;
//   - a pi seat with a live bridge reads none; without one, not_assessed;
//   - an agy working marker at any age reads none (it proves the relay is
//     on and hides nothing); an agy seat without a marker reads
//     not_assessed.
func TestRunOpsChecksDialogStateTable(t *testing.T) {
	writeMarker := func(t *testing.T, root, handle string, marker wakeDialogMarker, mtime time.Time) {
		t.Helper()
		raw, err := json.Marshal(marker)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(fsq.AgentBase(root, handle), wakeDialogFileName)
		if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	seat := func(t *testing.T, root, handle, identity string) {
		t.Helper()
		if err := fsq.EnsureAgentDirs(root, handle); err != nil {
			t.Fatal(err)
		}
		rec := agentidentity.New(handle, identity, "", time.Now())
		data, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(agentidentity.Path(root, handle), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// guardOn installs the Claude Code dialog guard the way the wake's
	// install command does, in a HOME whose settings the guard reads, and
	// puts a fake claude binary on PATH for the version probe. The hooks'
	// command names the test binary, which exists, so the binary check
	// the guard makes passes.
	guardClaudeOn := func(t *testing.T) {
		t.Helper()
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("CLAUDE_CONFIG_DIR", "")
		fakeClaudeOnPath(t, "2.1.310")
		bin, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		hooks := dialogguard.ClaudeHooks(bin, dialogguard.ClaudeEventsFor(dialogguard.InstalledClaudeVersion()))
		if err := claude.InstallCommandHooks(home, hooks); err != nil {
			t.Fatal(err)
		}
	}
	// guardCursorOn installs the Cursor dialog guard the same way: the
	// hooks' command names the test binary, which exists, so the binary
	// check the guard makes passes.
	guardCursorOn := func(t *testing.T) {
		t.Helper()
		home := t.TempDir()
		t.Setenv("HOME", home)
		bin, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		if err := hookfile.InstallCursorCommandHooksAt(filepath.Join(home, ".cursor", "hooks.json"), cursorDialogHooks(bin)); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(t *testing.T) string {
		t.Helper()
		root := secureTempDirForTest(t)
		if err := fsq.EnsureRootDirs(root); err != nil {
			t.Fatal(err)
		}
		if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1, Agents: []string{"alice", "pi1", "agy1"}}, true); err != nil {
			t.Fatal(err)
		}
		return root
	}
	dialogOf := func(t *testing.T, root, handle string) *opsAgentDialog {
		t.Helper()
		result := runOpsChecks(root, "test_source", false)
		for _, a := range result.Agents {
			if a.Handle == handle {
				return a.Dialog
			}
		}
		t.Fatalf("no agent %s in %+v", handle, result.Agents)
		return nil
	}
	now := time.Now()

	// agent-message-queue-cl2z: a long pi prompt retained its old none state
	// after a cold doctor start because its marker had no process identity.
	t.Run("a matching old pi prompt stays flagged after the marker bound", func(t *testing.T) {
		root := seed(t)
		seat(t, root, "pi1", harness.Pi)
		now := time.Now().UTC()
		old := now.Add(-2 * time.Hour)
		generation := "same-generation"
		writeMarker(t, root, "pi1", wakeDialogMarker{Schema: 1, Event: "ui_prompt", Harness: harness.Pi, Kind: "select", PID: os.Getpid(), SessionGeneration: generation, PromptID: "01234567-89ab-cdef-0123-456789abcdef", OpenedAt: old.Format(time.RFC3339)}, old)
		writeLiveness := func(gen string, openPrompts int, processStart ...string) {
			start := ""
			if len(processStart) > 0 {
				start = processStart[0]
			}
			dir := filepath.Join(root, "agents", "pi1", "extensions", "pi-bridge")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(map[string]any{"protocol": "amq:pi-bridge:v1", "live": true, "pid": os.Getpid(), "process_start": start, "session_generation": gen, "surface": "tui", "bridge_revision": 9, "doorbell": true, "open_prompts": openPrompts})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "bridge.liveness"), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		writeLiveness(generation, 1)
		freshTime := time.Now().UTC()
		writeMarker(t, root, "pi1", wakeDialogMarker{Schema: 1, Event: "ui_prompt", Harness: harness.Pi, Kind: "select", PID: os.Getpid(), SessionGeneration: generation, PromptID: "01234567-89ab-cdef-0123-456789abcdef", OpenedAt: freshTime.Format(time.RFC3339)}, freshTime)
		fresh := dialogOf(t, root, "pi1")
		if fresh.State != dialogStateOpen || fresh.PromptID != "01234567-89ab-cdef-0123-456789abcdef" {
			t.Fatalf("fresh pi dialog = %+v, want open prompt with its id", fresh)
		}
		writeMarker(t, root, "pi1", wakeDialogMarker{Schema: 1, Event: "ui_prompt", Harness: harness.Pi, Kind: "select", PID: os.Getpid(), SessionGeneration: generation, PromptID: "01234567-89ab-cdef-0123-456789abcdef", OpenedAt: old.Format(time.RFC3339)}, old)
		d := dialogOf(t, root, "pi1")
		if d.State != dialogStateUnconfirmed || d.Harness != harness.Pi || d.What != "select" || d.PromptID != "01234567-89ab-cdef-0123-456789abcdef" {
			t.Fatalf("matching cold-start pi dialog = %+v, want retained unconfirmed prompt", d)
		}
		writeLiveness("replacement-generation", 1)
		if d = dialogOf(t, root, "pi1"); d == nil || d.State != dialogStateNone {
			t.Fatalf("replacement generation dialog = %+v, want none", d)
		}
		writeLiveness(generation, 1, "replacement-process")
		if d = dialogOf(t, root, "pi1"); d == nil || d.State != dialogStateNone {
			t.Fatalf("replacement process dialog = %+v, want none", d)
		}
		writeMarker(t, root, "pi1", wakeDialogMarker{Schema: 1, Event: "ui_prompt", Harness: harness.Pi, Kind: "select", PID: os.Getpid(), SessionGeneration: generation, PromptID: "01234567-89ab-cdef-0123-456789abcdef", OpenedAt: old.Format(time.RFC3339)}, old)
		writeLiveness(generation, 0)
		if d = dialogOf(t, root, "pi1"); d == nil || d.State != dialogStateNone {
			t.Fatalf("closed prompt dialog = %+v, want none", d)
		}
	})

	t.Run("a pi prompt with an other identity uses its live bridge", func(t *testing.T) {
		root := seed(t)
		// The field seat's discovery record says other; its rev-9 bridge
		// and this pi select marker are the delivery path that ran.
		seat(t, root, "pi1", harness.Other)
		fresh := now.Add(-2 * time.Minute)
		writeMarker(t, root, "pi1", wakeDialogMarker{Schema: 1, Event: "ui_prompt", Harness: harness.Pi, Kind: "select", OpenedAt: fresh.UTC().Format(time.RFC3339)}, fresh)
		dir := filepath.Join(root, "agents", "pi1", "extensions", "pi-bridge")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		liveness := `{"protocol":"amq:pi-bridge:v1","live":true,"pid":1,"process_start":"field-bridge","session_generation":"g1","surface":"tui","bridge_revision":9,"doorbell":true}`
		if err := os.WriteFile(filepath.Join(dir, "bridge.liveness"), []byte(liveness), 0o600); err != nil {
			t.Fatal(err)
		}
		d := dialogOf(t, root, "pi1")
		if d == nil || d.State != dialogStateOpen || d.Harness != harness.Pi || d.What != "select" || d.OpenedAt == "" || d.AgeSeconds == nil || *d.AgeSeconds < 0 {
			t.Fatalf("dialog = %+v, want the pi select prompt with its age, not the other identity's Quiet seat", d)
		}
	})

	t.Run("a marker three hours old reads unconfirmed", func(t *testing.T) {
		root := seed(t)
		guardClaudeOn(t)
		seat(t, root, "alice", harness.Claude)
		old := now.Add(-3 * time.Hour)
		writeMarker(t, root, "alice", wakeDialogMarker{Schema: 1, Event: "PermissionRequest", Tool: "Bash", OpenedAt: old.UTC().Format(time.RFC3339)}, old)
		d := dialogOf(t, root, "alice")
		if d == nil || d.State != dialogStateUnconfirmed {
			t.Fatalf("dialog = %+v, want state %q: a marker that still exists may still wait, never none", d, dialogStateUnconfirmed)
		}
	})

	// Review finding: a dropped long name left the board no tool to match.
	t.Run("a long MCP tool name stays whole", func(t *testing.T) {
		root := seed(t)
		seat(t, root, "alice", harness.Claude)
		tool := "mcp__server__" + strings.Repeat("x", 128-len("mcp__server__"))
		writeMarker(t, root, "alice", wakeDialogMarker{Schema: 1, Event: "PermissionRequest", Tool: tool, OpenedAt: now.Add(-time.Minute).UTC().Format(time.RFC3339)}, now.Add(-time.Minute))
		if d := dialogOf(t, root, "alice"); d == nil || d.What != tool {
			t.Fatalf("dialog = %+v, want the whole tool name", d)
		}
	})

	t.Run("a hostile what reads empty in the JSON and the row", func(t *testing.T) {
		root := seed(t)
		seat(t, root, "alice", harness.Claude)
		hostile := "Bash\nrm -rf /\x1b]0;pwned\a" + strings.Repeat("x", 3000)
		writeMarker(t, root, "alice", wakeDialogMarker{Schema: 1, Event: "PermissionRequest", Tool: hostile, OpenedAt: now.Add(-time.Minute).UTC().Format(time.RFC3339)}, now.Add(-time.Minute))
		d := dialogOf(t, root, "alice")
		if d == nil || d.State != dialogStateOpen {
			t.Fatalf("dialog = %+v, want open", d)
		}
		if d.What != "" {
			t.Fatalf("what = %q, want empty: the marker text is not a name", d.What)
		}
		// The text row takes the same check through dialogRowNote: a
		// hostile what says "a prompt" with no bracket, never the marker
		// text.
		note := dialogRowNote(opsAgent{Dialog: &opsAgentDialog{State: dialogStateOpen, What: dialogName(hostile), OpenedAt: now.Add(-time.Minute).UTC().Format(time.RFC3339)}}, now)
		if strings.Contains(note, "pwned") || strings.Contains(note, "\n") || strings.Contains(note, "(") {
			t.Fatalf("text note carries the hostile tool text: %q", note)
		}
		if !strings.Contains(note, "dialog open, opened") {
			t.Fatalf("text note = %q, want a prompt with its age", note)
		}
	})

	t.Run("a guardless Claude Code seat with no marker reads not_assessed", func(t *testing.T) {
		root := seed(t)
		seat(t, root, "alice", harness.Claude)
		d := dialogOf(t, root, "alice")
		if d == nil || d.State != dialogStateNotAssessed {
			t.Fatalf("dialog = %+v, want %q: no marker and no fact the guard is on", d, dialogStateNotAssessed)
		}
	})

	t.Run("a pi seat with a live bridge reads none, without one not_assessed", func(t *testing.T) {
		root := seed(t)
		seat(t, root, "pi1", harness.Pi)
		d := dialogOf(t, root, "pi1")
		if d == nil || d.State != dialogStateNotAssessed {
			t.Fatalf("dialog = %+v, want %q: no marker and no live bridge", d, dialogStateNotAssessed)
		}
		dir := filepath.Join(root, "agents", "pi1", "extensions", "pi-bridge")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		liveness := `{"protocol":"amq:pi-bridge:v1","live":true,"pid":1,"session_generation":"g1","surface":"tui","doorbell":true}`
		if err := os.WriteFile(filepath.Join(dir, "bridge.liveness"), []byte(liveness), 0o600); err != nil {
			t.Fatal(err)
		}
		d = dialogOf(t, root, "pi1")
		if d == nil || d.State != dialogStateNone {
			t.Fatalf("dialog = %+v, want %q behind a live bridge heartbeat", d, dialogStateNone)
		}
	})

	t.Run("a Cursor seat: its Startup marker reads open, a guardless none reads not_assessed", func(t *testing.T) {
		root := seed(t)
		// The product's own spellings: coop exec records the identity
		// harness from harness.ResolveInvocation (Cursor's CLI is "agent",
		// with "cursor-agent" as its legacy executable) and coop_exec_trust
		// writes the marker's harness as the stable name the hooks send.
		seat(t, root, "alice", harness.Cursor)
		d := dialogOf(t, root, "alice")
		if d == nil || d.State != dialogStateNotAssessed {
			t.Fatalf("dialog = %+v, want %q: no marker and no fact the guard is on", d, dialogStateNotAssessed)
		}
		writeMarker(t, root, "alice", wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: harness.Cursor, OpenedAt: now.Add(-time.Minute).UTC().Format(time.RFC3339)}, now.Add(-time.Minute))
		d = dialogOf(t, root, "alice")
		if d == nil || d.State != dialogStateOpen {
			t.Fatalf("dialog = %+v, want open: the Cursor Startup marker is the trust prompt", d)
		}
		// A Cursor non-startup marker proves nothing: Cursor queues a
		// prompt during an approval, so a tool-call marker says nothing
		// about a dialog. With the guard off it is not a wait either.
		writeMarker(t, root, "alice", wakeDialogMarker{Schema: 1, Event: "preToolUse", Harness: harness.Cursor, Tool: "Bash", OpenedAt: now.Add(-time.Minute).UTC().Format(time.RFC3339)}, now.Add(-time.Minute))
		d = dialogOf(t, root, "alice")
		if d == nil || d.State != dialogStateNotAssessed {
			t.Fatalf("dialog = %+v, want not_assessed: a Cursor tool-call marker proves no prompt and the guard is off", d)
		}
	})

	// A marker that is not a prompt marker never gives open or
	// unconfirmed, whatever the guard says: with the source on it reads
	// none (it proves the source works, like an agy working marker),
	// with the source off not_assessed. Otherwise every Cursor tool
	// call would raise a may-wait, an Inbox item and a check problem.
	t.Run("a Cursor tool-call marker with the guard on reads none, never a may", func(t *testing.T) {
		root := seed(t)
		guardCursorOn(t)
		seat(t, root, "alice", harness.Cursor)
		writeMarker(t, root, "alice", wakeDialogMarker{Schema: 1, Event: "preToolUse", Harness: harness.Cursor, Tool: "Shell", OpenedAt: now.Add(-time.Minute).UTC().Format(time.RFC3339)}, now.Add(-time.Minute))
		d := dialogOf(t, root, "alice")
		if d == nil || d.State != dialogStateNone {
			t.Fatalf("dialog = %+v, want %q: a tool-call marker proves the source works and no prompt", d, dialogStateNone)
		}
		// Both recorded spellings name the same harness: the provider name
		// launch.json stores and the stable name the hooks write.
		if a, b := dialogHarnessName(launch.CursorProvider), dialogHarnessName(harness.Cursor); a != b || a != harness.Cursor {
			t.Fatalf("dialogHarnessName(%q) = %q, dialogHarnessName(%q) = %q; one Cursor, one name", launch.CursorProvider, a, harness.Cursor, b)
		}
	})

	// The board shows the WAKE's truth: the wake's own inspection holds a
	// startup marker by its freshness alone (the wake's quiet hold), so a
	// marker that ages out reads may still wait even though its launch is
	// a live process — the launch proof is not part of the inspection, and
	// a suspected gap goes to the wake, not to a board-side override.
	t.Run("a Startup marker whose launch is a live process reads its age, never closed", func(t *testing.T) {
		root := seed(t)
		seat(t, root, "alice", harness.Cursor)
		self, err := launch.HolderOf(os.Getpid())
		if err != nil {
			t.Fatal(err)
		}
		fresh := now.Add(-time.Minute)
		writeMarker(t, root, "alice", wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: harness.Cursor, Launch: &self, OpenedAt: fresh.UTC().Format(time.RFC3339)}, fresh)
		d := dialogOf(t, root, "alice")
		if d == nil || d.State != dialogStateOpen {
			t.Fatalf("dialog = %+v, want open: the launch runs, the marker is fresh", d)
		}
		// Past the wake's quiet hold the marker reads unknown, and with
		// no guard installed that reads closed at the recipient view: the
		// seat is not measured. The wake's truth, not a board-side proof.
		old := now.Add(-3 * time.Hour)
		writeMarker(t, root, "alice", wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: harness.Cursor, Launch: &self, OpenedAt: old.UTC().Format(time.RFC3339)}, old)
		d = dialogOf(t, root, "alice")
		if d == nil || d.State != dialogStateNotAssessed {
			t.Fatalf("dialog = %+v, want %q: the wake holds a guardless Cursor marker only while it is fresh", d, dialogStateNotAssessed)
		}
	})

	// The board applies no holder inspection of its own: an unverified
	// launch (a live pid with a start token the process state cannot
	// confirm, an empty start token, a pid from another pid namespace)
	// changes nothing here — the wake's freshness rule alone decides.
	t.Run("a startup marker whose launch is unverified keeps its state", func(t *testing.T) {
		root := seed(t)
		seat(t, root, "alice", harness.Codex)
		old := now.Add(-time.Minute)
		// A pid that runs, recorded with an empty start token:
		// classifyHolder cannot confirm the identity.
		writeMarker(t, root, "alice", wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: harness.Codex, Launch: &launch.HolderIdentity{PID: os.Getpid()}, OpenedAt: old.UTC().Format(time.RFC3339)}, old)
		d := dialogOf(t, root, "alice")
		if d == nil || d.State != dialogStateOpen {
			t.Fatalf("dialog = %+v, want open: an unverified launch is not a gone proof", d)
		}
		// A recorded start token that matches nothing readable: without
		// a boot id the mismatch reads unverified (the recorded token
		// alone cannot prove a pid swap on this platform).
		if state, why := launch.InspectHolder(launch.HolderIdentity{PID: os.Getpid(), ProcessStart: "amq-test-never-matches"}); state != launch.LeaseUnverified {
			t.Fatalf("InspectHolder = %s (%s), fixture must be unverified, not %s", state, why, state)
		}
		writeMarker(t, root, "alice", wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: harness.Codex, Launch: &launch.HolderIdentity{PID: os.Getpid(), ProcessStart: "amq-test-never-matches"}, OpenedAt: old.UTC().Format(time.RFC3339)}, old)
		d = dialogOf(t, root, "alice")
		if d == nil || d.State != dialogStateOpen {
			t.Fatalf("dialog = %+v, want open: an unprovable launch keeps the marker", d)
		}
	})

	// A proven-dead launch pid does not prove the prompt gone: the launch
	// can be a harness launcher whose child owns the screen. The wake keeps
	// the Startup hold, and the board reports what the wake holds.
	t.Run("a Cursor startup marker with a dead launch still reads what the wake reads", func(t *testing.T) {
		root := seed(t)
		seat(t, root, "alice", harness.Cursor)
		fresh := now.Add(-time.Minute)
		writeMarker(t, root, "alice", wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: harness.Cursor, Launch: &launch.HolderIdentity{PID: 999999999, ProcessStart: "1"}, OpenedAt: fresh.UTC().Format(time.RFC3339)}, fresh)
		d := dialogOf(t, root, "alice")
		if d == nil || d.State != dialogStateOpen {
			t.Fatalf("dialog = %+v, want %q: the wake's inspection holds the fresh marker; the board reports it", d, dialogStateOpen)
		}
	})

	t.Run("an agy working marker at any age reads none, no marker not_assessed", func(t *testing.T) {
		root := seed(t)
		seat(t, root, "agy1", harness.Agy)
		d := dialogOf(t, root, "agy1")
		if d == nil || d.State != dialogStateNotAssessed {
			t.Fatalf("dialog = %+v, want %q: no marker and no live relay fact", d, dialogStateNotAssessed)
		}
		// A fresh working marker (the wake's quiet hold still covers it):
		// it proves the relay is on.
		fresh := now.Add(-2 * time.Minute)
		writeMarker(t, root, "agy1", wakeDialogMarker{Schema: 1, Event: "OSC7501", Harness: harness.Agy, Kind: "working", OpenedAt: fresh.UTC().Format(time.RFC3339)}, now.Add(-time.Minute))
		d = dialogOf(t, root, "agy1")
		if d == nil || d.State != dialogStateNone {
			t.Fatalf("dialog = %+v, want %q: a working marker proves the relay is on while it is fresh", d, dialogStateNone)
		}
	})
}

// The Cursor seat a person started through coop exec: the Startup marker
// holds the doorbell until Cursor's own sessionStart hook or a prompt
// releases it. Its ready proof is the native acknowledgement file the
// launched session's hook writes; a stale ready file matches nothing.
func TestClaudeNativeReadyProof(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
		t.Fatal(err)
	}
	dir, err := openExistingWakeAgentDir(root, "alice")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	holder := launch.HolderIdentity{PID: 4242, ProcessStart: "1"}
	if claudeNativeReadyCloses(dir, "s1", holder) {
		t.Fatal("no ready file yet: the acknowledgement is unavailable")
	}
	// The acknowledgement the launched session's own hook writes.
	ready, err := json.Marshal(claudeNativeReady{Schema: 1, SessionID: "s1", Launch: holder})
	if err != nil {
		t.Fatal(err)
	}
	if err := dir.withFD(func(fd int) error {
		return writeWakeRepairMetadataAt(fd, dir, claudeNativeReadyName, "native startup acknowledgement", append(ready, '\n'), claudeNativeMetadataLimit)
	}); err != nil {
		t.Fatal(err)
	}
	if !claudeNativeReadyCloses(dir, "s1", holder) {
		t.Fatal("the matching ready file is the wake's own close proof")
	}
	// A ready file of another launch proves nothing.
	other, err := json.Marshal(claudeNativeReady{Schema: 1, SessionID: "s1", Launch: launch.HolderIdentity{PID: 7, ProcessStart: "1"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := dir.withFD(func(fd int) error {
		return writeWakeRepairMetadataAt(fd, dir, claudeNativeReadyName, "native startup acknowledgement", append(other, '\n'), claudeNativeMetadataLimit)
	}); err != nil {
		t.Fatal(err)
	}
	// The marker's holder (4242) reads no close out of a file that names
	// another launch, and the other launch reads no close either until its
	// own marker asks.
	if claudeNativeReadyCloses(dir, "s1", holder) {
		t.Fatal("another launch's ready file must not close this marker's holder")
	}
}

type dialogNoticeRunner struct {
	calls []struct {
		to   string
		body string
	}
	body string
}

func (r *dialogNoticeRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	r.calls = append(r.calls, struct {
		to   string
		body string
	}{to: argv[5], body: r.body})
	return nil, nil
}

func (r *dialogNoticeRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

func (r *dialogNoticeRunner) WithInput(body io.Reader) board.Runner {
	raw, err := io.ReadAll(body)
	if err != nil {
		panic(err)
	}
	return &dialogNoticeInputRunner{parent: r, body: string(raw)}
}

type dialogNoticeInputRunner struct {
	parent *dialogNoticeRunner
	body   string
}

func (r *dialogNoticeInputRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	r.parent.calls = append(r.parent.calls, struct {
		to   string
		body string
	}{to: argv[5], body: r.body})
	return nil, nil
}

func (r *dialogNoticeInputRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

// Regression for agent-message-queue-c27z and PR #2346 reviews:
// feeds real Claude PermissionRequest stdin payloads into both real producers
// (amq wake dialog open and claude.RunPermissionHook), proving:
//  1. Genuine linkage when a per-invocation tool_use_id is present: separate
//     remote dialog ID (d-...) and shared canonical UUID prompt_id join through
//     runOpsChecks -> source.BuildAMQ -> board.Store -> board.Notify to deliver
//     a one-step Buzz answer notice only to user while lead stays locate-seat.
//  2. Mismatched tool_use_id (second identical call in the same session) falls
//     back to locate-seat for user rather than pointing at the earlier dialog.
//  3. Missing tool_use_id (current Claude PermissionRequest) fails closed with
//     empty prompt_id and falls back to locate-seat for user.
func TestClaudePermissionRequestJoinsRealProducersToOwnerNotice(t *testing.T) {
	baseRoot := secureTempDirForTest(t)
	seatRoot := filepath.Join(baseRoot, "s1")
	if err := fsq.EnsureRootDirs(seatRoot); err != nil {
		t.Fatal(err)
	}
	for _, handle := range []string{"floor", "lead", "worker"} {
		if err := fsq.EnsureAgentDirs(seatRoot, handle); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.WriteConfig(filepath.Join(seatRoot, "meta", "config.json"), config.Config{
		Version: 1,
		Agents:  []string{"floor", "lead", "worker"},
	}, true); err != nil {
		t.Fatal(err)
	}
	rec := agentidentity.New("worker", harness.Claude, "", time.Now().UTC())
	recBytes, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentidentity.Path(seatRoot, "worker"), recBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	home := secureTempDirForTest(t)
	t.Setenv("HOME", home)
	t.Setenv(binding.EnvPath, filepath.Join(home, ".amq", "remote", "binding.json"))
	t.Setenv(envRoot, seatRoot)
	t.Setenv(envMe, "worker")

	transcript := filepath.Join(secureTempDirForTest(t), "session.jsonl")
	if err := os.WriteFile(transcript, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	makePayload := func(toolUseID string) string {
		doc := map[string]any{
			"hook_event_name": "PermissionRequest",
			"session_id":      "sess-42",
			"transcript_path": transcript,
			"tool_name":       "Bash",
			"tool_input": map[string]any{
				"command":     "go test ./...",
				"description": "Run tests",
			},
		}
		if toolUseID != "" {
			doc["tool_use_id"] = toolUseID
		}
		b, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	// Open the remote dialog with tool_use_id="toolu_01" via real claude.RunPermissionHook.
	bindingName := "worker-demo-s1"
	ddir, err := dialog.DirFor(bindingName)
	if err != nil {
		t.Fatal(err)
	}
	runApprovalHook := func(payload string) dialog.Request {
		done := make(chan struct{})
		hookExited := make(chan int, 1)
		go func() {
			var stdout bytes.Buffer
			hookExited <- claude.RunPermissionHook(strings.NewReader(payload), &stdout, done, func(claude.Seat) (string, error) {
				return bindingName, nil
			})
		}()
		var got dialog.Request
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			reqs, _, readErr := dialog.OpenRequestsBounded(ddir, func(string) bool { return true }, func(r dialog.Request) bool {
				return len(r.Options) > 0
			}, 16, 16)
			if readErr == nil && len(reqs) == 1 {
				got = reqs[0]
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		close(done)
		if code := <-hookExited; code != 0 {
			t.Fatalf("RunPermissionHook exit = %d; want 0", code)
		}
		if got.ID == "" {
			t.Fatal("RunPermissionHook did not write an open dialog request")
		}
		return got
	}

	payloadMatched := makePayload("toolu_01")
	req := runApprovalHook(payloadMatched)
	if !dialog.ValidDialogID(req.ID) || !dialog.ValidPromptID(req.PromptID) || req.ID == req.PromptID {
		t.Fatalf("dialog IDs = (id=%q, prompt_id=%q); want separate valid dialog ID and canonical UUID prompt_id", req.ID, req.PromptID)
	}

	envDoc, err := json.Marshal(map[string]any{
		"root":         seatRoot,
		"base_root":    baseRoot,
		"session_name": "s1",
		"me":           "floor",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessionsDoc, err := json.Marshal(map[string]any{
		"sessions": []map[string]any{{"name": "s1", "kind": "canonical", "path": seatRoot, "agents": []string{"floor", "lead", "worker"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	whoDoc, err := json.Marshal([]map[string]any{{
		"name":   "s1",
		"scope":  "session",
		"root":   seatRoot,
		"agents": []map[string]string{{"handle": "floor"}, {"handle": "lead"}, {"handle": "worker"}},
	}})
	if err != nil {
		t.Fatal(err)
	}

	// Run one full wake-dialog -> doctor --ops -> BuildAMQ -> Store.Commit -> Notify pass.
	runPass := func(t *testing.T, markerPayload string, remoteReq dialog.Request) []string {
		t.Helper()
		// Clear prior wake dialog entries so each subcase tests one fresh open marker.
		_ = os.RemoveAll(filepath.Join(fsq.AgentBase(seatRoot, "worker"), wakeDialogFileName))
		if err := runWakeDialog([]string{"open"}, strings.NewReader(markerPayload)); err != nil {
			t.Fatalf("runWakeDialog open: %v", err)
		}
		observed := time.Now().UTC().Truncate(time.Second)
		notifyAt := observed.Add(15*time.Minute + 5*time.Second)
		opsDoc, err := json.Marshal(map[string]any{"ops": runOpsChecks(seatRoot, "test_source", false)})
		if err != nil {
			t.Fatal(err)
		}
		res := source.BuildAMQ(source.AMQCapture{
			Env:         envDoc,
			SessionList: sessionsDoc,
			Who:         whoDoc,
			Doctor:      map[string][]byte{"s1": opsDoc},
			ThreadOpen:  []byte(`{"schema":"amq/thread-open/v1","threads":[]}`),
			ObservedAt:  notifyAt,
		})
		if res.Status != board.StatusOK {
			t.Fatalf("BuildAMQ status = %s (%s)", res.Status, res.Detail)
		}
		_ = os.RemoveAll(filepath.Join(baseRoot, "extensions", "board"))
		rootID, err := fsq.StableTreeIdentity(baseRoot)
		if err != nil {
			t.Fatal(err)
		}
		store, err := board.NewStore(baseRoot, rootID, "00112233445566778899aabbccddeeff")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Init(context.Background()); err != nil {
			t.Fatal(err)
		}
		initial, err := store.ReadContext(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Commit(context.Background(), board.Acquisition{
			ProjectID: initial.ProjectID,
			Input: board.Input{
				Now:     notifyAt,
				Results: []board.NamedResult{{Name: "amq", Result: res}},
			},
		}); err != nil {
			t.Fatal(err)
		}
		cfg := board.DefaultConfig()
		cfg.StaleAfter = 30 * time.Minute
		runner := &dialogNoticeRunner{}
		plan := board.NotifyPlan{
			Sender:     "floor",
			Recipients: []string{"lead"},
			Session:    "s1",
			Config:     cfg,
			Env:        board.Env{Run: runner},
			Store:      store,
			Roster: []board.RosterEntry{
				{Session: "s1", Handle: "floor", ValidHandle: true},
				{Session: "s1", Handle: "lead", ValidHandle: true},
				{Session: "s1", Handle: "worker", ValidHandle: true},
			},
			Now: func() time.Time { return notifyAt },
			RemoteOpenDialogs: func(context.Context) ([]board.RemoteOpenDialog, error) {
				return []board.RemoteOpenDialog{{
					ID:          remoteReq.ID,
					PromptID:    remoteReq.PromptID,
					Root:        seatRoot,
					Handle:      "worker",
					Tool:        remoteReq.Tool,
					ChannelName: "worker · demo/s1 @ box",
					AnswerHint:  dialog.AnswerHint(remoteReq),
				}}, nil
			},
		}
		report := board.Notify(context.Background(), plan)
		if report.Err != nil || report.NoticeErr != nil {
			t.Fatalf("board.Notify: err=%v noticeErr=%v", report.Err, report.NoticeErr)
		}
		var out []string
		for _, call := range runner.calls {
			out = append(out, call.to+" "+call.body)
		}
		return out
	}

	inspection := "`amq wake check --me worker --json --locate-seat --session s1`"
	wantLead := "lead s1/worker waits on a prompt, 15 min; inspect the seat's terminal pane: " + inspection
	wantUserRemote := `user s1/worker waits on a prompt, 15 min; answer in Buzz channel "worker · demo/s1 @ box" (dialog ` + req.ID + `): React ✅ = 1, ❌ = Deny, or reply a number / yes / no; or inspect the seat's terminal pane: ` + inspection + ` (Bash)`
	wantUserFallback := "user s1/worker waits on a prompt, 15 min; inspect the seat's terminal pane: " + inspection + " (Bash)"

	// 1. Genuine linkage: same per-invocation tool_use_id on both producers.
	if got := runPass(t, payloadMatched, req); !slices.Equal(got, []string{wantLead, wantUserRemote}) {
		t.Fatalf("matched notices got = %q\nwant = %q", got, []string{wantLead, wantUserRemote})
	}

	// 2. Mismatched repeated identical call (toolu_02 vs open dialog toolu_01)
	// must fall back to locate-seat.
	if got := runPass(t, makePayload("toolu_02"), req); !slices.Equal(got, []string{wantLead, wantUserFallback}) {
		t.Fatalf("mismatched tool_use_id notices got = %q\nwant = %q", got, []string{wantLead, wantUserFallback})
	}

	// 3. Missing tool_use_id (real current Claude PermissionRequest) must fail
	// closed to locate-seat even when an open Bash dialog exists for the seat.
	if got := runPass(t, makePayload(""), req); !slices.Equal(got, []string{wantLead, wantUserFallback}) {
		t.Fatalf("missing tool_use_id notices got = %q\nwant = %q", got, []string{wantLead, wantUserFallback})
	}
}

// Regression for agent-message-queue-hggv: non-terminal pi actionGate writes
// advisory-only gate-dialogs/<prompt_id>.json evidence scoped to (generation,
// pid, root, handle, prompt_id). It must never trigger a wake delivery hold,
// must preserve real .wake.dialog markers in either order, must fail closed on
// generation/root/handle mismatch, and must join end-to-end through doctor --ops
// -> source.BuildAMQ -> board.Store -> board.Notify to offer the one-step Buzz
// answer only to user beyond the reminder threshold.
func TestPiNonTerminalActionGateAdvisoryPromptIDJoinsWithoutWakeHold(t *testing.T) {
	baseRoot := secureTempDirForTest(t)
	seatRoot := filepath.Join(baseRoot, "s1")
	if err := fsq.EnsureRootDirs(seatRoot); err != nil {
		t.Fatal(err)
	}
	for _, handle := range []string{"floor", "lead", "worker"} {
		if err := fsq.EnsureAgentDirs(seatRoot, handle); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.WriteConfig(filepath.Join(seatRoot, "meta", "config.json"), config.Config{
		Version: 1,
		Agents:  []string{"floor", "lead", "worker"},
	}, true); err != nil {
		t.Fatal(err)
	}
	rec := agentidentity.New("worker", harness.Pi, "", time.Now().UTC())
	recBytes, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentidentity.Path(seatRoot, "worker"), recBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	opened := now.Add(-15 * time.Minute)
	generation := "pi-rpc-gen-1"
	promptID := "550e8400-e29b-41d4-a716-446655440000"
	dialogID := "d-0123456789abcdef0123456789abcdef"

	bridgeDir := filepath.Join(seatRoot, "agents", "worker", "extensions", "pi-bridge")
	gateDir := filepath.Join(bridgeDir, "gate-dialogs")
	if err := os.MkdirAll(gateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeLiveness := func(gen string, live bool) {
		body, err := json.Marshal(map[string]any{
			"protocol":           "amq:pi-bridge:v1",
			"live":               live,
			"pid":                os.Getpid(),
			"session_generation": gen,
			"surface":            "rpc",
			"bridge_revision":    12,
			"doorbell":           false,
			"open_prompts":       0,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bridgeDir, "bridge.liveness"), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeAdvisory := func(fileName string, fields map[string]any) {
		body, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(gateDir, fileName), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeLiveness(generation, true)
	writeAdvisory(promptID+".json", map[string]any{
		"schema":             1,
		"harness":            harness.Pi,
		"kind":               "confirm",
		"prompt_id":          promptID,
		"dialog_id":          dialogID,
		"opened_at":          opened.Format(time.RFC3339),
		"pid":                os.Getpid(),
		"session_generation": generation,
		"root":               seatRoot,
		"handle":             "worker",
	})

	// 1. Zero wake hold: advisory gate dialog must never hold wake delivery.
	agentDir, err := openExistingWakeAgentDir(seatRoot, "worker")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agentDir.Close() }()
	wakeState, err := wakeDialogSourceInDir(agentDir, harness.Pi)(now)
	if err != nil || wakeState != wakeDialogClosed {
		t.Fatalf("wakeDialogSourceInDir = (%v, %v); want wakeDialogClosed (no wake hold)", wakeState, err)
	}

	// 2. End-to-end doctor --ops -> BuildAMQ -> Store.Commit -> Notify beyond
	// the 15-minute reminder threshold delivers Buzz answer only to user.
	opsDoc, err := json.Marshal(map[string]any{"ops": runOpsChecks(seatRoot, "test_source", false)})
	if err != nil {
		t.Fatal(err)
	}
	envDoc, err := json.Marshal(map[string]any{"root": seatRoot, "base_root": baseRoot, "session_name": "s1", "me": "floor"})
	if err != nil {
		t.Fatal(err)
	}
	sessionsDoc, err := json.Marshal(map[string]any{
		"sessions": []map[string]any{{"name": "s1", "kind": "canonical", "path": seatRoot, "agents": []string{"floor", "lead", "worker"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	whoDoc, err := json.Marshal([]map[string]any{{
		"name": "s1", "scope": "session", "root": seatRoot,
		"agents": []map[string]string{{"handle": "floor"}, {"handle": "lead"}, {"handle": "worker"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	res := source.BuildAMQ(source.AMQCapture{
		Env: envDoc, SessionList: sessionsDoc, Who: whoDoc,
		Doctor:     map[string][]byte{"s1": opsDoc},
		ThreadOpen: []byte(`{"schema":"amq/thread-open/v1","threads":[]}`),
		ObservedAt: now,
	})
	if res.Status != board.StatusOK {
		t.Fatalf("BuildAMQ status = %s (%s)", res.Status, res.Detail)
	}
	rootID, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(baseRoot, rootID, "00112233445566778899aabbccddeeff")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Commit(context.Background(), board.Acquisition{
		ProjectID: initial.ProjectID,
		Input:     board.Input{Now: now, Results: []board.NamedResult{{Name: "amq", Result: res}}},
	}); err != nil {
		t.Fatal(err)
	}
	gateReq := dialog.Request{
		ID:       dialogID,
		PromptID: promptID,
		Harness:  harness.Pi,
		Options: []dialog.Option{
			{N: 1, Label: "Allow", Value: "1"},
			{N: 2, Label: "Deny", Value: "2", Deny: true},
		},
	}
	runner := &dialogNoticeRunner{}
	plan := board.NotifyPlan{
		Sender: "floor", Recipients: []string{"lead"}, Session: "s1",
		Config: board.DefaultConfig(), Env: board.Env{Run: runner}, Store: store,
		Roster: []board.RosterEntry{
			{Session: "s1", Handle: "floor", ValidHandle: true},
			{Session: "s1", Handle: "lead", ValidHandle: true},
			{Session: "s1", Handle: "worker", ValidHandle: true},
		},
		Now: func() time.Time { return now },
		RemoteOpenDialogs: func(context.Context) ([]board.RemoteOpenDialog, error) {
			return []board.RemoteOpenDialog{{
				ID:          gateReq.ID,
				PromptID:    gateReq.PromptID,
				Root:        seatRoot,
				Handle:      "worker",
				ChannelName: "worker · demo/s1 @ box",
				AnswerHint:  dialog.AnswerHint(gateReq),
			}}, nil
		},
	}
	report := board.Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("board.Notify: err=%v noticeErr=%v", report.Err, report.NoticeErr)
	}
	var got []string
	for _, call := range runner.calls {
		got = append(got, call.to+" "+call.body)
	}
	inspection := "`amq wake check --me worker --json --locate-seat --session s1`"
	wantLead := "lead s1/worker may still wait on a prompt, opened 15 min ago, not confirmed; inspect the seat's terminal pane: " + inspection
	wantUser := `user s1/worker may still wait on a prompt, opened 15 min ago, not confirmed; answer in Buzz channel "worker · demo/s1 @ box" (dialog ` + dialogID + `): React ✅ = 1, ❌ = Deny, or reply a number / yes / no; or inspect the seat's terminal pane: ` + inspection + ` (confirm)`
	if !slices.Equal(got, []string{wantLead, wantUser}) {
		t.Fatalf("notices got = %q\nwant = %q", got, []string{wantLead, wantUser})
	}

	// 3. Real .wake.dialog (ui_prompt) takes precedence while present; removing
	// it reveals the still-open advisory gate dialog unchanged.
	uiPromptID := "660e8400-e29b-41d4-a716-446655440000"
	uiOpened := now.Add(-2 * time.Minute)
	uiBytes, err := json.Marshal(wakeDialogMarker{
		Schema: 1, Event: "ui_prompt", Harness: harness.Pi, Kind: "select",
		PID: os.Getpid(), SessionGeneration: generation, PromptID: uiPromptID,
		OpenedAt: uiOpened.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	wakePath := filepath.Join(fsq.AgentBase(seatRoot, "worker"), wakeDialogFileName)
	if err := os.WriteFile(wakePath, append(uiBytes, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(wakePath, uiOpened, uiOpened); err != nil {
		t.Fatal(err)
	}
	if d := agentDialogState(seatRoot, "worker", harness.Pi, now); d.State != dialogStateOpen || d.What != "select" || d.PromptID != uiPromptID {
		t.Fatalf("with ui_prompt present: dialog = %+v; want open select %q", d, uiPromptID)
	}
	if err := os.Remove(wakePath); err != nil {
		t.Fatal(err)
	}
	if d := agentDialogState(seatRoot, "worker", harness.Pi, now); d.State != dialogStateUnconfirmed || d.What != "confirm" || d.PromptID != promptID {
		t.Fatalf("after ui_prompt removed: dialog = %+v; want unconfirmed confirm %q", d, promptID)
	}

	// 4. Fail-closed negatives: replacement generation or shutdown liveness ignores
	// the old advisory gate file.
	writeLiveness("replacement-gen", true)
	if d := agentDialogState(seatRoot, "worker", harness.Pi, now); d.State == dialogStateOpen || d.State == dialogStateUnconfirmed || d.PromptID != "" {
		t.Fatalf("replacement generation dialog = %+v; want ignored", d)
	}
	writeLiveness(generation, false)
	if d := agentDialogState(seatRoot, "worker", harness.Pi, now); d.State == dialogStateOpen || d.State == dialogStateUnconfirmed || d.PromptID != "" {
		t.Fatalf("shutdown liveness dialog = %+v; want ignored", d)
	}
}

// A Grok seat's prompt reads open from the marker its status relay writes.
// Past the quiet hold a marker still on disk reads unconfirmed unless its
// relay is proven gone. An unreadable Grok marker reads unconfirmed at any
// age. With no prompt marker nothing proves that Grok reports its status, so
// the seat reads not_assessed, never none. agy keeps its own rule past the
// quiet hold.
func TestDoctorReportsGrokPrompts(t *testing.T) {
	now := time.Now()
	past := now.Add(wakeDialogQuietHold + time.Minute)
	relayGone := func(m *wakeDialogMarker) {
		gone := launch.LocalHolder(99999999, "1", "")
		m.Host = &gone
	}
	for _, tc := range []struct {
		name  string
		relay osc7501Harness
		kind  string
		// edit changes the marker the relay wrote.
		edit   func(*wakeDialogMarker)
		spoil  string
		closed bool
		at     time.Time
		state  string
		what   string
	}{
		{name: "permission open", relay: grokStatus, kind: "permission", at: now, state: dialogStateOpen, what: "permission"},
		{name: "question open", relay: grokStatus, kind: "question", at: now, state: dialogStateOpen, what: "question"},
		{name: "sign-in open", relay: grokStatus, kind: "auth", at: now, state: dialogStateOpen, what: "auth"},
		{name: "past the quiet hold, relay runs", relay: grokStatus, kind: "question", at: past, state: dialogStateUnconfirmed, what: "question"},
		// Review of the Grok prompt board change: past the hold these
		// readings are unknown, and the board took not_assessed as closed.
		{name: "past the quiet hold, no relay recorded", relay: grokStatus, kind: "question", edit: func(m *wakeDialogMarker) { m.Host = nil }, at: past, state: dialogStateUnconfirmed, what: "question"},
		{name: "past the quiet hold, relay in another pid namespace", relay: grokStatus, kind: "question", edit: func(m *wakeDialogMarker) { m.Host.PIDNamespace = "4026539999" }, at: past, state: dialogStateUnconfirmed, what: "question"},
		{name: "past the quiet hold, unreadable marker", relay: grokStatus, kind: "question", spoil: "bad JSON", at: past, state: dialogStateUnconfirmed},
		// Maintainer review of the same change: an unreadable Grok marker
		// must stay unconfirmed, including while it is still fresh.
		{name: "fresh, mode 0000", relay: grokStatus, kind: "question", spoil: "mode 0000", at: now, state: dialogStateUnconfirmed},
		{name: "past the quiet hold, mode 0000", relay: grokStatus, kind: "question", spoil: "mode 0000", at: past, state: dialogStateUnconfirmed},
		{name: "fresh, mode 0644", relay: grokStatus, kind: "question", spoil: "mode 0644", at: now, state: dialogStateUnconfirmed},
		{name: "past the quiet hold, mode 0644", relay: grokStatus, kind: "question", spoil: "mode 0644", at: past, state: dialogStateUnconfirmed},
		{name: "fresh, symlink", relay: grokStatus, kind: "question", spoil: "symlink", at: now, state: dialogStateUnconfirmed},
		{name: "past the quiet hold, symlink", relay: grokStatus, kind: "question", spoil: "symlink", at: past, state: dialogStateUnconfirmed},
		{name: "fresh, too large", relay: grokStatus, kind: "question", spoil: "too large", at: now, state: dialogStateUnconfirmed},
		{name: "past the quiet hold, too large", relay: grokStatus, kind: "question", spoil: "too large", at: past, state: dialogStateUnconfirmed},
		{name: "fresh, bad JSON", relay: grokStatus, kind: "question", spoil: "bad JSON", at: now, state: dialogStateUnconfirmed},
		{name: "past the quiet hold, bad JSON", relay: grokStatus, kind: "question", spoil: "bad JSON", at: past, state: dialogStateUnconfirmed},
		{name: "fresh, bad JSON, file time in the future", relay: grokStatus, kind: "question", spoil: "future", at: now, state: dialogStateUnconfirmed},
		{name: "past the quiet hold, bad JSON, file time in the future", relay: grokStatus, kind: "question", spoil: "future", at: past, state: dialogStateUnconfirmed},
		{name: "relay gone", relay: grokStatus, kind: "permission", edit: relayGone, at: now, state: dialogStateNotAssessed},
		{name: "relay gone, past the quiet hold", relay: grokStatus, kind: "permission", edit: relayGone, at: past, state: dialogStateNotAssessed},
		{name: "prompt answered", relay: grokStatus, kind: "permission", closed: true, at: now, state: dialogStateNotAssessed},
		{name: "no marker", relay: grokStatus, at: now, state: dialogStateNotAssessed},
		{name: "unknown kind", relay: grokStatus, kind: "permission", edit: func(m *wakeDialogMarker) { m.Kind = "other" }, at: now, state: dialogStateNotAssessed},
		{name: "unknown event", relay: grokStatus, kind: "permission", edit: func(m *wakeDialogMarker) { m.Event = "Other" }, at: now, state: dialogStateNotAssessed},
		{name: "agy permission open", relay: agyStatus, kind: "permission", at: now, state: dialogStateOpen, what: "permission"},
		{name: "agy past the quiet hold", relay: agyStatus, kind: "permission", at: past, state: dialogStateNotAssessed},
		{name: "agy past the quiet hold, unreadable marker", relay: agyStatus, kind: "permission", spoil: "bad JSON", at: past, state: dialogStateNotAssessed},
	} {
		t.Run(tc.relay.name+" "+tc.name, func(t *testing.T) {
			if tc.spoil == "mode 0000" && os.Geteuid() == 0 {
				t.Skip("mode 0000 is readable as root")
			}
			root := secureTempDirForTest(t)
			if err := fsq.EnsureAgentDirs(root, "worker"); err != nil {
				t.Fatal(err)
			}
			sink, err := newOSC7501Sink(root, "worker", tc.relay, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sink.Close() })
			if tc.kind != "" {
				sink.onState("blocked", tc.kind, "")
			}
			if tc.closed {
				sink.onState("working", "", "")
			}
			path := filepath.Join(fsq.AgentBase(root, "worker"), wakeDialogFileName)
			if tc.edit != nil || tc.spoil == "bad JSON" || tc.spoil == "future" {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if tc.edit == nil {
					raw = []byte("{")
				} else {
					var marker wakeDialogMarker
					if err := json.Unmarshal(raw, &marker); err != nil {
						t.Fatal(err)
					}
					tc.edit(&marker)
					if raw, err = json.Marshal(marker); err != nil {
						t.Fatal(err)
					}
					raw = append(raw, '\n')
				}
				if err := os.WriteFile(path, raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// Review finding: the shared clock made a fresh agy marker look
			// future-dated after slow rows. Take each row's clock at execution.
			at := time.Now().Add(tc.at.Sub(now))
			switch tc.spoil {
			case "mode 0000":
				if err := os.Chmod(path, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
			case "mode 0644":
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				target := path + ".target"
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(target, raw, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			case "too large":
				if err := os.WriteFile(path, bytes.Repeat([]byte("x"), maxWakeMetadataFileBytes+1), 0o600); err != nil {
					t.Fatal(err)
				}
			case "future":
				future := at.Add(time.Hour)
				if err := os.Chtimes(path, future, future); err != nil {
					t.Fatal(err)
				}
			}
			d := agentDialogState(root, "worker", tc.relay.name, at)
			if d.State != tc.state || d.What != tc.what || d.Harness != tc.relay.name {
				t.Fatalf("dialog = %+v, want %s with what %q and harness %s", d, tc.state, tc.what, tc.relay.name)
			}
			if waits := tc.what != ""; waits != (d.OpenedAt != "") {
				t.Fatalf("dialog = %+v, want opened_at only for a waiting prompt", d)
			}
		})
	}
}

// A Grok prompt the relay reports reaches the board through doctor --ops: the
// floor raises seat_waits_on_dialog and the owner's Inbox gets a blocking item.
func TestGrokPromptRaisesSeatWaitsOnDialog(t *testing.T) {
	baseRoot := secureTempDirForTest(t)
	seatRoot := filepath.Join(baseRoot, "s1")
	if err := fsq.EnsureRootDirs(seatRoot); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(seatRoot, "worker"); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(seatRoot, "meta", "config.json"), config.Config{Version: 1, Agents: []string{"worker"}}, true); err != nil {
		t.Fatal(err)
	}
	encode := func(v any) []byte {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if err := os.WriteFile(agentidentity.Path(seatRoot, "worker"), encode(agentidentity.New("worker", harness.Grok, "", time.Now())), 0o600); err != nil {
		t.Fatal(err)
	}
	sink, err := newOSC7501Sink(seatRoot, "worker", grokStatus, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	sink.onState("blocked", "permission", "")

	at := time.Now().UTC().Add(board.DialogWaitDefault + time.Minute)
	res := source.BuildAMQ(source.AMQCapture{
		Env: encode(map[string]any{"root": seatRoot, "base_root": baseRoot, "session_name": "s1", "me": "worker"}),
		SessionList: encode(map[string]any{"sessions": []map[string]any{
			{"name": "s1", "kind": "canonical", "path": seatRoot, "agents": []string{"worker"}},
		}}),
		Who: encode([]map[string]any{
			{"name": "s1", "scope": "session", "root": seatRoot, "agents": []map[string]string{{"handle": "worker"}}},
		}),
		Doctor:     map[string][]byte{"s1": encode(map[string]any{"ops": runOpsChecks(seatRoot, "test_source", false)})},
		ThreadOpen: []byte(`{"schema":"amq/thread-open/v1","threads":[]}`),
		ObservedAt: at,
	})
	if res.Status != board.StatusOK {
		t.Fatalf("BuildAMQ status = %s (%s)", res.Status, res.Detail)
	}
	cfg := board.DefaultConfig()
	snapshot := board.Snapshot{PublishedAt: at, Input: board.Input{Now: at, Results: []board.NamedResult{{Name: "amq", Result: res}}}}
	model := snapshot.Project(cfg, at, "test")
	problems, err := board.Check(model, cfg, at)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(problems, func(p board.Problem) bool {
		return p.Kind == board.ProblemSeatWaitsOnDialog && p.Session == "s1" && p.Handle == "worker"
	}) {
		t.Fatalf("problems = %+v, want %s for s1/worker", problems, board.ProblemSeatWaitsOnDialog)
	}
	if !slices.ContainsFunc(model.Inbox.Items, func(it board.OwnerItem) bool {
		return it.Kind == "prompt" && it.Blocking && strings.Contains(it.Summary, "(permission)")
	}) {
		t.Fatalf("inbox = %+v, want a blocking prompt item naming permission", model.Inbox.Items)
	}
}
