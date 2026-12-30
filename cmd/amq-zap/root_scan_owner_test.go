//go:build darwin || linux

package main

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

// Regression: after an owner send, agents/user/ holds
// .instruction-capture.lock, .instruction-cleanup.lock and
// .instruction-capture-generation. The scanner must not refuse them.
// Bead: agent-message-queue-rywg
func TestOwnerEvidenceFilesPassScanner(t *testing.T) {
	base, _ := slot(t, func(b string) {
		mustOK(t, fsq.EnsureAgentDirs(b, "user"))
		mustOK(t, fsq.EnsureAgentDirs(b, "alice"))

		// Simulate what WithOwnerEvidenceLock creates.
		put(t, b+"/agents/user/.instruction-capture.lock", nil)
		put(t, b+"/agents/user/.instruction-cleanup.lock", nil)
		put(t, b+"/agents/user/.instruction-capture-generation", []byte("3 3\n"))
		// PR #2817 review: notice delivery leaves this advisory lock in agents/user/.
		put(t, b+"/agents/user/.standing-order-notice-delivery.lock", nil)

		// A normal message so the queue is not empty.
		msg, err := (format.Message{Header: format.Header{ID: "x", From: "alice", To: []string{"bob"}, Thread: "test"}, Body: "inert"}).Marshal()
		mustOK(t, err)
		put(t, b+"/agents/alice/outbox/sent/x.md", msg)
	})
	file := t.TempDir() + "/snapshot.tar"
	_, err := offline("export", base, file, "")
	mustOK(t, err)
}

// capture.json is host-local: the scanner skips it (decode check only).
func TestCaptureJSONPassesScanner(t *testing.T) {
	base, _ := slot(t, func(b string) {
		mustOK(t, fsq.EnsureAgentDirs(b, "alice"))
		mustOK(t, os.MkdirAll(b+"/agents/alice/extensions/instructions", 0700))
		put(t, b+"/agents/alice/extensions/instructions/capture.json", []byte(`{"schema":1,"enabled":false,"seat":"alice","root_namespace":"/x","harness":"tmux","native_session":"s","target_id":"t","instance":"i","max_records":100,"max_age_seconds":86400}`))

		msg, err := (format.Message{Header: format.Header{ID: "x", From: "alice", To: []string{"bob"}, Thread: "test"}, Body: "inert"}).Marshal()
		mustOK(t, err)
		put(t, b+"/agents/alice/outbox/sent/x.md", msg)
	})
	file := t.TempDir() + "/snapshot.tar"
	_, err := offline("export", base, file, "")
	mustOK(t, err)
}

// Regression: agent-message-queue-usb0. Closed seats leave these host-local
// files behind: the mail waiter's lock, owner and state, the record of a held
// doorbell, the compaction and submit evidence, an upgrade attempt that no wake
// can finish, a refused restart, a replaced target, an open dialog, a control
// socket, and unpublished temp files of killed writers. A dispatched item
// leaves its lock. They must neither refuse the export nor travel in it.
func TestSeatLeftoversStayOnHost(t *testing.T) {
	files := map[string][]byte{
		".rewake-hook.lock":                 nil,
		".rewake-hook.owner":                append(encoded(t, "65639-1798050114432789000"), '\n'),
		".rewake-hook.owner.tmp.2871340967": nil,
		".rewake-hook-state.json": append(encoded(t, map[string]any{
			"schema": 1, "claude_session": "session-1", "rang_ids": []string{"x"},
		}), '\n'),
		".held-hook.json": encoded(t, map[string]any{
			"schema": 1, "generation": "g1", "primary_in_flight": true,
			"possibly_submitted": map[string]any{"x.md": map[string]any{"device": 1, "inode": 2}},
		}),
		".wake.compact.json": append(encoded(t, map[string]any{
			"schema": 1, "session_id": "session-1", "source": "pre-compact",
		}), '\n'),
		".held-hook.json.tmp.96982.928cd35dbf13309e978b51ef":        nil,
		".presence.json.tmp.96982.928cd35dbf13309e978b51ef":         []byte(`{"schema":`),
		".presence.json.tmp-1798050114432789000":                    nil,
		".presence.json.tmp-1798050114432789000-96982-928cd35dbf13": nil,
		".stop-hook-state.json.tmp.2871340967":                      nil,
		".stop-owed-state.json":                                     []byte(`{"schema":1,"last_turn_end":"2026-12-28T10:00:00Z"}` + "\n"),
		".stop-owed-state.json.tmp.2871340967":                      nil,
		".wake.compact.json.tmp.2871340967":                         nil,
		".wake-owner-marks.json":                                    []byte(`{"ids":["2026-12-28T10-00-00.000Z_pid1_abcd"]}` + "\n"),
		".wake-owner-marks.json.tmp.96982.928cd35dbf13309e978b51ef": nil,
		".wake.submit": encoded(t, map[string]any{
			"host": map[string]any{"pid": 65639, "process_start": "1797951886.187274000", "boot_id": "b"},
			"tty":  "/dev/ttys004", "at": "2026-12-23T15:00:00Z",
		}),
		".wake.selfupgrade.attempt": encoded(t, map[string]any{
			"schema": 2, "attempts": []selfupgrade.Attempt{selfupgrade.NewAttempt(selfupgrade.ImageEvidence{
				Platform: runtime.GOOS, Device: 1, Inode: 2, Size: 3,
				SHA256: "sha256:" + strings.Repeat("a", 64), EmbeddedVersion: "0.295.0",
			}, time.Now())},
		}),
		".wake.restart.quarantined.20261202T155128.170318000Z": nil,
		".wake.target.quarantined.20261202T155128.170318000Z":  nil,
		// Regression: agent-message-queue-e4g4. The doctor removed the lock of a
		// crashed wake, and what stayed refused the next transfer.
		".wake.target": encoded(t, map[string]any{"schema": 1, "mode": "inject-via"}),
		".wake.state":  encoded(t, map[string]any{"schema": 1}),
		// One seat holds a directory of dialogs, the other a single record.
		".wake.dialog/legacy.json": append(encoded(t, map[string]any{
			"schema": 1, "kind": "Startup", "opened_at": "2026-12-23T15:00:00.123456789Z",
		}), '\n'),
		".wake.dialog/" + strings.Repeat("0123456789abcdef", 2) + ".json": append(encoded(t, map[string]any{
			"schema": 1, "event": "PreToolUse", "tool_use_id": "t1", "opened_at": "2026-12-23T15:00:00Z",
		}), '\n'),
		".wake.dialog.tmp.96982.928cd35dbf13309e978b51ef":             nil,
		".wake.dialog.tmp.96982.0b9f6c1e-3d57-4a86-9c2f-6e1a7d40b385": nil,
		// Regression: agent-message-queue-xn04. A killed writer left this directory.
		".wake.dialog.dir.tmp.96982.928cd35dbf13309e978b51ef/legacy.json":                                           []byte(`{"schema":`),
		".wake.dialog.dir.tmp.96982.928cd35dbf13309e978b51ef/.wake.dialog.entry.tmp.96982.0123456789abcdef01234567": nil,
		"../bob/.wake.dialog": append(encoded(t, map[string]any{
			"schema": 1, "event": "PermissionRequest", "opened_at": "2026-07-23T15:00:00Z",
		}), '\n'),
		"../../extensions/dispatch/" + strings.Repeat("0123456789abcdef", 4) + ".lock": nil,
	}
	const socket = ".w.0123456789abcdef"
	base, _ := slot(t, func(b string) {
		mustOK(t, fsq.EnsureAgentDirs(b, "alice"))
		for name, data := range files {
			put(t, filepath.Join(b, "agents/alice", name), data)
		}
		// A relative name keeps the socket path below the system limit.
		t.Chdir(b + "/agents/alice")
		listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket})
		mustOK(t, err)
		listener.SetUnlinkOnClose(false)
		mustOK(t, listener.Close())
		files[socket] = nil

		msg, err := (format.Message{Header: format.Header{ID: "x", From: "alice", To: []string{"bob"}, Thread: "test"}, Body: "inert"}).Marshal()
		mustOK(t, err)
		put(t, b+"/agents/alice/outbox/sent/x.md", msg)
	})
	file := t.TempDir() + "/snapshot.tar"
	_, err := offline("export", base, file, "")
	mustOK(t, err)
	archive, err := os.ReadFile(file)
	mustOK(t, err)
	if !bytes.Contains(archive, []byte("agents/alice/outbox/sent/x.md")) {
		t.Fatal("export must hold the message")
	}
	for name := range files {
		if bytes.Contains(archive, []byte(filepath.Base(name))) {
			t.Errorf("export must not hold %s", name)
		}
	}
}

// instruction-headers.json is a derived cache: the scanner skips it.
func TestInstructionHeaderCachePassesScanner(t *testing.T) {
	base, _ := slot(t, func(b string) {
		mustOK(t, fsq.EnsureAgentDirs(b, "alice"))
		mustOK(t, os.MkdirAll(filepath.Join(b, "extensions", "instructions"), 0700))
		put(t, filepath.Join(b, "extensions", "instructions", "instruction-headers.json"), []byte(`{"version":1,"entries":{}}`))

		msg, err := (format.Message{Header: format.Header{ID: "x", From: "alice", To: []string{"bob"}, Thread: "test"}, Body: "inert"}).Marshal()
		mustOK(t, err)
		put(t, b+"/agents/alice/outbox/sent/x.md", msg)
	})
	file := t.TempDir() + "/snapshot.tar"
	_, err := offline("export", base, file, "")
	mustOK(t, err)
}

// Staged captures refuse as unsettled.
func TestStagedCaptureRefusesScanner(t *testing.T) {
	base, _ := slot(t, func(b string) {
		mustOK(t, fsq.EnsureAgentDirs(b, "user"))
		mustOK(t, fsq.EnsureAgentDirs(b, "alice"))
		put(t, b+"/agents/user/outbox/sent/.amq-capture-abcdef0123456789-deadbeef.md", []byte("staged"))

		msg, err := (format.Message{Header: format.Header{ID: "x", From: "alice", To: []string{"bob"}, Thread: "test"}, Body: "inert"}).Marshal()
		mustOK(t, err)
		put(t, b+"/agents/alice/outbox/sent/x.md", msg)
	})
	file := t.TempDir() + "/snapshot.tar"
	_, err := offline("export", base, file, "")
	if err == nil {
		t.Fatal("expected UNSETTLED_STATE for staged capture")
	}
	if !strings.Contains(err.Error(), "UNSETTLED_STATE") {
		t.Fatalf("expected UNSETTLED_STATE, got: %v", err)
	}
	resolved, resolveErr := filepath.EvalSymlinks(base)
	mustOK(t, resolveErr)
	for _, want := range []string{"amq send --root " + hookfile.ShellQuote(resolved), "--me user", "--to user", "--allow-self", "--body 'Ingest staged owner captures before the transfer.'"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("expected %q in ingest step, got: %v", want, err)
		}
	}
}

// Malformed generation file refuses.
func TestMalformedGenerationRefuses(t *testing.T) {
	base, _ := slot(t, func(b string) {
		mustOK(t, fsq.EnsureAgentDirs(b, "user"))
		mustOK(t, fsq.EnsureAgentDirs(b, "alice"))
		put(t, b+"/agents/user/.instruction-capture-generation", []byte("not-a-number\n"))

		msg, err := (format.Message{Header: format.Header{ID: "x", From: "alice", To: []string{"bob"}, Thread: "test"}, Body: "inert"}).Marshal()
		mustOK(t, err)
		put(t, b+"/agents/alice/outbox/sent/x.md", msg)
	})
	file := t.TempDir() + "/snapshot.tar"
	_, err := offline("export", base, file, "")
	if err == nil {
		t.Fatal("expected refusal for malformed generation")
	}
	if !strings.Contains(err.Error(), "UNSUPPORTED_STATE") {
		t.Fatalf("expected UNSUPPORTED_STATE, got: %v", err)
	}
	if !strings.Contains(err.Error(), ".instruction-capture-generation") {
		t.Fatalf("expected file name in error, got: %v", err)
	}
}
