//go:build darwin || linux

package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

// Agent-message-queue-4d0l review: a shortcut to presence.Touch wrote a
// nested <mailbox>/agents/<handle> path. Refresh must use the retained mailbox
// capability and write <mailbox>/presence.json, reproducing that exact defect.
func TestWakeRefreshTouchesActualMailboxPresence(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
		t.Fatal(err)
	}
	agentDir, err := openWakeAgentDir(root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agentDir.Close() }()
	before := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := presence.Write(root, presence.New("claude", "busy", "refresh", before)); err != nil {
		t.Fatal(err)
	}
	if err := touchWakePresenceInDir(agentDir, "claude"); err != nil {
		t.Fatal(err)
	}
	got, err := presence.Read(root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	if got.LastSeen == before.UTC().Format(time.RFC3339Nano) || got.LastSeen == "" {
		t.Fatalf("last_seen was not refreshed: %#v", got)
	}
	if got.Status != "busy" || got.Note != "refresh" {
		t.Fatalf("refresh changed durable presence fields: %#v", got)
	}
	if _, err := os.Stat(filepath.Join(agentDir.path, "agents")); !os.IsNotExist(err) {
		t.Fatalf("refresh created mailbox/agents, err=%v", err)
	}
}

// A presence update read the file, a wake committed its doorbell state, and
// the update then wrote its stale snapshot over it, so the wake read as ready
// and unparked (PR #1161 review, reproduced under the race detector).
func TestPresenceUpdateKeepsWakeWriteCommittedMidUpdate(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
		t.Fatal(err)
	}
	agentDir, err := openWakeAgentDir(root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agentDir.Close() }()

	wakeDone := make(chan error, 1)
	if _, err := presence.SetStatus(root, "claude", "busy", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := presence.Update(root, "claude", func(p *presence.Presence) {
		// Presence writers are serialized by one lock, so a competing writer
		// cannot acquire it while this callback holds its snapshot.
		release, ok, err := lock.TryExclusive(filepath.Join(root, "agents", "claude", presence.LockName))
		if err != nil {
			t.Error(err)
		} else if ok {
			release()
			t.Error("presence lock was free inside Update; a wake write could interleave with the update")
		}
		go func() { wakeDone <- setWakeDoorbellStatusInDir(agentDir, "claude", true, 3, "", "") }()
		p.Note = "reviewing"
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-wakeDone; err != nil {
		t.Fatal(err)
	}
	got, err := presence.Read(root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	if !got.DoorbellParked || got.DoorbellAttempts != 3 || got.Note != "reviewing" {
		t.Fatalf("presence = %#v, want the wake's parked doorbell and the update's note", got)
	}
}
