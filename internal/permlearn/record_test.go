package permlearn

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func openRecordRoot(t *testing.T) *fsq.DeliveryRoot {
	t.Helper()
	home := t.TempDir()
	identity, err := fsq.SnapshotDeliveryRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(home, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

func recordedEvent(t *testing.T, project string) Event {
	t.Helper()
	return recordedEventAt(t, "/work/"+project)
}

func recordedEventAt(t *testing.T, cwd string) Event {
	t.Helper()
	event, err := Parse(recordedPayload(t, cwd), time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return event
}

func recordedPayload(t *testing.T, cwd string) []byte {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse", "tool_name": "Bash", "cwd": cwd,
		"tool_input": map[string]any{"command": "go test ./..."},
	})
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func TestParseAtRootSharesSubfolderAndSymlink(t *testing.T) {
	root := filepath.Join(t.TempDir(), "shared")
	subfolder := filepath.Join(root, "cmd", "tool")
	if err := os.MkdirAll(subfolder, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	fromSubfolder, err := ParseAtRoot(recordedPayload(t, subfolder), now, root)
	if err != nil {
		t.Fatal(err)
	}
	fromAlias, err := ParseAtRoot(recordedPayload(t, alias), now, alias)
	if err != nil {
		t.Fatal(err)
	}
	if Key(fromSubfolder) != Key(fromAlias) || fromSubfolder.ProjectID != fromAlias.ProjectID {
		t.Fatalf("same project split: %+v != %+v", fromSubfolder, fromAlias)
	}
}

func TestProjectIdentityRefusesUncertainSymlink(t *testing.T) {
	root := filepath.Join(t.TempDir(), "loop")
	if err := os.Symlink("loop", root); err != nil {
		t.Fatal(err)
	}
	payload := recordedPayload(t, root)
	if _, err := ParseAtRoot(payload, time.Now(), root); err == nil {
		t.Fatal("uncertain project root produced a learning identity")
	}
}

func TestProjectIdentitySeparatesSameBasenameRoots(t *testing.T) {
	base := t.TempDir()
	firstRoot := filepath.Join(base, "alice", "shared")
	secondRoot := filepath.Join(base, "bob", "shared")
	for _, root := range []string{firstRoot, secondRoot} {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	first := recordedEventAt(t, firstRoot)
	second := recordedEventAt(t, secondRoot)
	if Key(first) == Key(second) {
		t.Fatalf("same-basename projects share key %q", Key(first))
	}
	storeRoot := openRecordRoot(t)
	if err := RecordEvent(storeRoot, first); err != nil {
		t.Fatal(err)
	}
	if err := RecordEvent(storeRoot, second); err != nil {
		t.Fatal(err)
	}
	state, err := readRecordedState(storeRoot)
	if err != nil || len(state.Records) != 2 {
		t.Fatalf("records = %d, %v", len(state.Records), err)
	}
}

func TestRecordEventCoalescesSources(t *testing.T) {
	root := openRecordRoot(t)
	event := recordedEvent(t, "project")
	if err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	event.Denied = true
	if err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	state, err := readRecordedState(root)
	if err != nil || len(state.Records) != 1 {
		t.Fatalf("records = %d, %v", len(state.Records), err)
	}
	record := state.Records[string(Key(event))]
	if len(record.Sources) != 2 || record.Sources[0] != SourceDenied || record.Sources[1] != SourcePrompt {
		t.Fatalf("sources = %+v", record.Sources)
	}
}

func TestRecordEventRecentRepeatSkipsWrite(t *testing.T) {
	root := openRecordRoot(t)
	event := recordedEvent(t, "project")
	if err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root.Base(), recordStateDir, "state.json")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("recent repeat replaced state: before %v, after %v, %v", before, after, err)
	}
}

func TestRecordEventZapAdmission(t *testing.T) {
	root := openRecordRoot(t)
	if err := zapgate.SlotAdd(root.Base(), filepath.Join(root.Base(), "control"), "env", "inc"); err != nil {
		t.Fatal(err)
	}
	if err := RecordEvent(root, recordedEvent(t, "project")); err != nil {
		t.Fatalf("registered slot: %v", err)
	}
	if err := zapgate.Pause(root.Base()); err != nil {
		t.Fatal(err)
	}
	if err := RecordEvent(root, recordedEvent(t, "other")); err == nil {
		t.Fatal("paused slot accepted a write")
	}
}

func TestRecordEventConcurrentCallsAccountForEveryWriter(t *testing.T) {
	root := openRecordRoot(t)
	const workers = 20
	events := make([]Event, workers)
	for i := range events {
		events[i] = recordedEvent(t, fmt.Sprintf("project-%d", i))
	}
	var wg sync.WaitGroup
	var recorded, busy atomic.Int32
	errs := make(chan error, workers)
	for i := range events {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			switch err := RecordEvent(root, events[worker]); {
			case err == nil:
				recorded.Add(1)
			case errors.Is(err, errRecordLockBusy):
				busy.Add(1)
			default:
				errs <- err
			}
		}(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent recorders did not finish")
	}
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	state, err := readRecordedState(root)
	if err != nil || len(state.Records) != int(recorded.Load()) || recorded.Load() == 0 || recorded.Load()+busy.Load() != workers {
		t.Fatalf("recorded = %d, busy = %d, state = %d, %v", recorded.Load(), busy.Load(), len(state.Records), err)
	}
}

func TestRecordEventDropsOldestAtCap(t *testing.T) {
	root := openRecordRoot(t)
	hot := recordedEvent(t, "project")
	t0 := hot.At
	hotKey := string(Key(hot))
	hot.Shape, hot.Reason = "", ""
	state := recordedState{Version: 1, Records: map[string]recordedPattern{
		hotKey: {Key: PatternKey(hotKey), Event: hot, Sources: []Source{SourcePrompt}, FirstSeen: t0, LastSeen: t0},
	}}
	for i := 1; i < maxRecordedPatterns; i++ {
		key := fmt.Sprintf("key-%04d", i)
		state.Records[key] = recordedPattern{Key: PatternKey(key), Sources: []Source{SourcePrompt},
			LastSeen: t0.Add(30 * time.Minute).Add(time.Duration(i) * time.Nanosecond)}
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(recordStateDir, "state.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	hot.At = t0.Add(23 * time.Hour)
	if err := RecordEvent(root, hot); err != nil {
		t.Fatal(err)
	}
	newEvent := recordedEvent(t, "new-project")
	newEvent.At = t0.Add(23*time.Hour + 30*time.Minute)
	if err := RecordEvent(root, newEvent); err != nil {
		t.Fatal(err)
	}
	state, err = readRecordedState(root)
	if err != nil || len(state.Records) != maxRecordedPatterns {
		t.Fatalf("records = %d, %v", len(state.Records), err)
	}
	if _, exists := state.Records["key-0001"]; exists {
		t.Fatal("once-used record was retained")
	}
	if record, exists := state.Records[hotKey]; !exists || !record.LastSeen.Equal(hot.At) {
		t.Fatalf("hot record = %+v, %t", record, exists)
	}
	if _, exists := state.Records[string(Key(newEvent))]; !exists {
		t.Fatal("new record was not stored")
	}
}

func TestRecordEventBusyLockSkipsWithinDeadline(t *testing.T) {
	root := openRecordRoot(t)
	file, err := root.OpenLockFile(recordStateDir, "state.lock", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	held, err := lock.TryLock(file)
	if err != nil || !held {
		t.Fatalf("lock = %t, %v", held, err)
	}
	defer func() { _ = lock.Unlock(file) }()
	result := make(chan error, 1)
	go func() { result <- RecordEvent(root, recordedEvent(t, "project")) }()
	select {
	case err := <-result:
		if !errors.Is(err, errRecordLockBusy) {
			t.Fatalf("busy record error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("busy recorder did not stop")
	}
}
