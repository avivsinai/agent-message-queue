package cli

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestRunListPagination(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("EnsureRootDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "bob"); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}

	// Create 5 messages with distinct timestamps and bodies. A bridged message
	// keeps its ID in the header and has another stored name.
	for i := 0; i < 5; i++ {
		name := "msg-" + string(rune('a'+i)) + ".md"
		if i == 2 {
			name = "xfer-host-1.md"
		}
		msg := format.Message{
			Header: format.Header{
				Schema:  1,
				ID:      "msg-" + string(rune('a'+i)),
				From:    "bob",
				To:      []string{"alice"},
				Thread:  "p2p/alice__bob",
				Subject: "Test " + string(rune('A'+i)),
				Created: "2025-12-24T10:00:0" + string(rune('0'+i)) + "Z",
			},
			Body: "body " + string(rune('A'+i)),
		}
		data, err := msg.Marshal()
		if err != nil {
			t.Fatalf("marshal msg %d: %v", i, err)
		}
		if _, err := deliverToInboxForTest(t, root, "alice", name, data); err != nil {
			t.Fatalf("deliver msg %d: %v", i, err)
		}
	}

	t.Run("no pagination returns all", func(t *testing.T) {
		items := runListJSON(t, root, "alice", 0, 0)
		if len(items) != 5 {
			t.Errorf("expected 5 items, got %d", len(items))
		}
	})

	t.Run("limit 2 returns first 2", func(t *testing.T) {
		items := runListJSON(t, root, "alice", 2, 0)
		if len(items) != 2 {
			t.Errorf("expected 2 items, got %d", len(items))
		}
		if items[0].ID != "msg-a" {
			t.Errorf("expected first item msg-a, got %s", items[0].ID)
		}
		if items[1].ID != "msg-b" {
			t.Errorf("expected second item msg-b, got %s", items[1].ID)
		}
	})

	t.Run("offset 2 skips first 2", func(t *testing.T) {
		items := runListJSON(t, root, "alice", 0, 2)
		if len(items) != 3 {
			t.Errorf("expected 3 items, got %d", len(items))
		}
		if items[0].ID != "msg-c" {
			t.Errorf("expected first item msg-c, got %s", items[0].ID)
		}
	})

	t.Run("limit 2 offset 2 returns middle 2", func(t *testing.T) {
		items := runListJSON(t, root, "alice", 2, 2)
		if len(items) != 2 {
			t.Errorf("expected 2 items, got %d", len(items))
		}
		if items[0].ID != "msg-c" {
			t.Errorf("expected first item msg-c, got %s", items[0].ID)
		}
		if items[1].ID != "msg-d" {
			t.Errorf("expected second item msg-d, got %s", items[1].ID)
		}
	})

	t.Run("offset beyond range returns empty", func(t *testing.T) {
		items := runListJSON(t, root, "alice", 0, 100)
		if len(items) != 0 {
			t.Errorf("expected 0 items, got %d", len(items))
		}
	})

	t.Run("include body shows the page and claims nothing", func(t *testing.T) {
		for range 2 {
			items := runListJSON(t, root, "alice", 2, 2, "--include-body")
			if len(items) != 2 || items[0].ID != "msg-c" || items[1].ID != "msg-d" {
				t.Fatalf("page = %+v, want msg-c and msg-d", items)
			}
			for i, want := range []string{"body C\n", "body D\n"} {
				if items[i].Body == nil || *items[i].Body != want {
					t.Errorf("%s body = %v, want %q", items[i].ID, items[i].Body, want)
				}
			}
		}
		items := runListJSON(t, root, "alice", 0, 0)
		if len(items) != 5 {
			t.Errorf("%d messages stay new, want 5", len(items))
		}
		for _, item := range items {
			if item.Body != nil {
				t.Errorf("%s has a body without --include-body", item.ID)
			}
		}
	})
}

func runListJSON(t *testing.T, root, agent string, limit, offset int, extra ...string) []listItem {
	t.Helper()
	args := []string{"--root", root, "--me", agent, "--json", "--new"}
	args = append(args, extra...)
	if limit > 0 {
		args = append(args, "--limit", strconv.Itoa(limit))
	}
	if offset > 0 {
		args = append(args, "--offset", strconv.Itoa(offset))
	}

	output, err := captureEnvStdout(t, func() error { return runList(args) })
	if err != nil {
		t.Fatalf("runList: %v", err)
	}

	var items []listItem
	if err := json.Unmarshal([]byte(output), &items); err != nil {
		t.Fatalf("unmarshal: %v (output: %s)", err, output)
	}
	return items
}

// list --session <typo> under a session pin refuses with a context mismatch
// instead of listing the pinned inbox (audit 2026-11-10).
func TestListSessionTypoUnderPinIsRefused(t *testing.T) {
	base := initializedSendMailboxRoot(t, "alice")
	pinned := filepath.Join(base, "collab")
	if err := fsq.EnsureRootDirs(pinned); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(pinned, "alice"); err != nil {
		t.Fatal(err)
	}
	pinSendSessionForTest(t, base, pinned, "collab")

	out, err := captureEnvStdout(t, func() error {
		return runList([]string{"--me", "alice", "--session", "typo", "--json"})
	})
	if err == nil || GetExitCode(err) != ExitContextMismatch {
		t.Fatalf("list --session typo: err=%v out=%q, want exit %d", err, out, ExitContextMismatch)
	}
}
