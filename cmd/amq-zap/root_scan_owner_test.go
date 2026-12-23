//go:build darwin || linux

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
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
// doorbell, the compaction evidence, and unpublished temp files of killed
// writers. They must neither refuse the export nor travel in it.
func TestMailWaiterFilesStayOnHost(t *testing.T) {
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
		".held-hook.json.tmp.96982.928cd35dbf13309e978b51ef": nil,
		".presence.json.tmp.96982.928cd35dbf13309e978b51ef":  []byte(`{"schema":`),
		".presence.json.tmp-1798050114432789000":             nil,
		".stop-hook-state.json.tmp.2871340967":               nil,
		".wake.compact.json.tmp.2871340967":                  nil,
	}
	base, _ := slot(t, func(b string) {
		mustOK(t, fsq.EnsureAgentDirs(b, "alice"))
		for name, data := range files {
			put(t, b+"/agents/alice/"+name, data)
		}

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
		if bytes.Contains(archive, []byte("agents/alice/"+name)) {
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
	if !strings.Contains(err.Error(), "amq send --me user") {
		t.Fatalf("expected ingest step in error, got: %v", err)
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
