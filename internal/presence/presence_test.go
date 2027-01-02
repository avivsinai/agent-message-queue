package presence

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestReadTreatsCutPresenceAsAbsent(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "agents", "alice", "presence.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"", `{"schema":1,"handle":"ali`} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(root, "alice"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Read(cut file) error=%v, want absence", err)
		}
	}
}

func TestSetStatusMissingMailboxDoesNotRecreateIt(t *testing.T) {
	for _, pinned := range []bool{false, true} {
		t.Run(fmt.Sprintf("pinned=%v", pinned), func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "removed")
			if err := fsq.EnsureRootDirs(root); err != nil {
				t.Fatal(err)
			}
			var err error
			if pinned {
				identity, snapshotErr := fsq.SnapshotDeliveryRoot(root)
				if snapshotErr != nil {
					t.Fatal(snapshotErr)
				}
				deliveryRoot, openErr := fsq.OpenDeliveryRoot(root, identity)
				if openErr != nil {
					t.Fatal(openErr)
				}
				defer func() { _ = deliveryRoot.Close() }()
				_, err = SetStatusDeliveryRoot(deliveryRoot, "alice", "active", "")
			} else {
				_, err = SetStatus(root, "alice", "active", "")
			}
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("missing mailbox error = %v", err)
			}
			if _, statErr := os.Stat(fsq.AgentBase(root, "alice")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("missing mailbox was recreated: %v", statErr)
			}
		})
	}
}

func TestSetStatusReplacesCutPresenceDeliveredRoot(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "agents", "alice", "presence.json")
	if err := os.WriteFile(path, []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveredRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveredRoot.Close() }()
	if _, err := SetStatusDeliveryRoot(deliveredRoot, "alice", "working", "present"); err != nil {
		t.Fatal(err)
	}
	got, err := Read(root, "alice")
	if err != nil || got.Status != "working" || got.Note != "present" {
		t.Fatalf("after replace: p=%+v err=%v", got, err)
	}
}

func TestPresenceReadWithoutInputHoldFields(t *testing.T) {
	var got Presence
	if err := Decode([]byte(`{"schema":1,"handle":"worker","status":"active","last_seen":"2026-12-23T10:00:00Z","doorbell_parked":true}`), &got); err != nil {
		t.Fatal(err)
	}
	value := reflect.ValueOf(got)
	for _, name := range []string{"InputHold", "InputHoldUntil"} {
		field := value.FieldByName(name)
		if !field.IsValid() {
			t.Errorf("Presence.%s is missing", name)
			continue
		}
		if field.String() != "" {
			t.Errorf("Presence.%s = %q, want empty for old JSON", name, field.String())
		}
	}
	if !got.DoorbellParked {
		t.Fatal("old doorbell state was not retained")
	}
}

func TestPresenceWriteRead(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2025, 12, 24, 15, 2, 33, 0, time.UTC)
	p := New("codex", "busy", "reviewing", now)
	if err := Write(root, p); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got, err := Read(root, "codex")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got.Handle != "codex" || got.Status != "busy" || got.Note != "reviewing" {
		t.Fatalf("unexpected presence: %+v", got)
	}
	if got.LastSeen == "" {
		t.Fatalf("expected LastSeen to be set")
	}
}

// A hook previously refreshed LastSeen through the generic presence
// writer, changing the age of the separate manual presence record.
func TestHookActivityPreservesManualPresence(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, "worker"); err != nil {
		t.Fatal(err)
	}
	before, err := SetStatus(root, "worker", "busy", "handed off")
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"idle", "running"} {
		background := state == "running"
		if _, err := SetHookActivity(root, "worker", state, "session-1", &background, true); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Read(root, "worker")
	if err != nil || got.Status != "busy" || got.Note != "handed off" || got.NoteAt != before.NoteAt || got.LastSeen != before.LastSeen {
		t.Fatalf("after hook activity: p=%+v err=%v", got, err)
	}
	activity := got.HookActivity
	if activity == nil || activity.State != "running" || !activity.BackgroundActive || activity.SessionID != "session-1" || activity.ObservedAt == "" {
		t.Fatalf("hook activity = %+v", activity)
	}
}

func TestHookRunningReplaceClearsFinished(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, "worker"); err != nil {
		t.Fatal(err)
	}
	if _, err := SetStatus(root, "worker", "finished", "handed off"); err != nil {
		t.Fatal(err)
	}
	background := false
	if _, err := SetHookActivity(root, "worker", "idle", "session-a", &background, true); err != nil {
		t.Fatal(err)
	}
	if _, err := SetHookActivity(root, "worker", "running", "session-a", &background, true); err != nil {
		t.Fatal(err)
	}
	got, err := Read(root, "worker")
	if err != nil || got.Status != "active" || got.Note != "handed off" {
		t.Fatalf("turn start did not clear only finished: %+v, err=%v", got, err)
	}
}

// A hook observation without a manual presence file must not invent an
// active status or a heartbeat that makes the seat look recently present.
func TestHookActivityDoesNotCreateManualPresence(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, "worker"); err != nil {
		t.Fatal(err)
	}
	background := false
	if _, err := SetHookActivity(root, "worker", "idle", "session-1", &background, true); err != nil {
		t.Fatal(err)
	}
	got, err := Read(root, "worker")
	if err != nil || got.Status != "" || got.LastSeen != "" || got.Note != "" || got.NoteAt != "" || got.HookActivity == nil {
		t.Fatalf("hook created manual presence = %+v, err=%v", got, err)
	}
}

// A hook-only record has no manual status by design, but a subsequent
// heartbeat must give it the normal active status instead of leaving it blank.
func TestTouchActivatesHookOnlyPresence(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, "worker"); err != nil {
		t.Fatal(err)
	}
	background := false
	if _, err := SetHookActivity(root, "worker", "idle", "session-1", &background, true); err != nil {
		t.Fatal(err)
	}
	if err := Touch(root, "worker"); err != nil {
		t.Fatal(err)
	}
	got, err := Read(root, "worker")
	if err != nil || got.Status != "active" || got.HookActivity == nil || got.HookActivity.State != "idle" {
		t.Fatalf("presence after heartbeat = %+v, err=%v", got, err)
	}
}

func TestTouchCreatesPresence(t *testing.T) {
	root := t.TempDir()
	if err := Touch(root, "alice"); err != nil {
		t.Fatalf("Touch (new): %v", err)
	}
	got, err := Read(root, "alice")
	if err != nil {
		t.Fatalf("Read after touch: %v", err)
	}
	if got.Handle != "alice" || got.Status != "active" {
		t.Fatalf("unexpected presence: %+v", got)
	}
}

func TestTouchPreservesExisting(t *testing.T) {
	root := t.TempDir()
	old := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	p := New("bob", "busy", "deep work", old)
	if err := Write(root, p); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := Touch(root, "bob"); err != nil {
		t.Fatalf("Touch (existing): %v", err)
	}
	got, err := Read(root, "bob")
	if err != nil {
		t.Fatalf("Read after touch: %v", err)
	}
	if got.Status != "busy" || got.Note != "deep work" {
		t.Fatalf("Touch should preserve status/note, got: %+v", got)
	}
	ts, err := time.Parse(time.RFC3339Nano, got.LastSeen)
	if err != nil {
		t.Fatalf("parse LastSeen: %v", err)
	}
	if time.Since(ts) > 5*time.Second {
		t.Fatalf("LastSeen not updated: %s", got.LastSeen)
	}
}

func TestNoteAtExistsIndependentlyOfWakeTouches(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-2 * time.Hour)
	if err := Write(root, New("worker", "busy", "waiting", old)); err != nil {
		t.Fatal(err)
	}
	if err := Touch(root, "worker"); err != nil {
		t.Fatal(err)
	}
	oldPresence, _ := Read(root, "worker")
	if oldPresence.NoteAt == "" || oldPresence.NoteAt == oldPresence.LastSeen {
		t.Fatalf("note timestamp=%q last_seen=%q", oldPresence.NoteAt, oldPresence.LastSeen)
	}
	if _, err := SetStatus(root, "worker", "off", "waiting"); err != nil {
		t.Fatal(err)
	}
	same, _ := Read(root, "worker")
	if same.NoteAt != oldPresence.NoteAt {
		t.Fatalf("same note refreshed: %q -> %q", oldPresence.NoteAt, same.NoteAt)
	}
	if _, err := SetStatus(root, "worker", "off", "done"); err != nil {
		t.Fatal(err)
	}
	next, _ := Read(root, "worker")
	if next.NoteAt == same.NoteAt {
		t.Fatal("changed note did not get its new timestamp")
	}
}
