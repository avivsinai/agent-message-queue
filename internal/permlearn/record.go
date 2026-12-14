package permlearn

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const (
	maxRecordedPatterns = 1000
	maxRecordedState    = 1 << 20
	recordLockWait      = 200 * time.Millisecond
	repeatWriteInterval = 24 * time.Hour
	recordStateDir      = "extensions/permlearn"
)

var errRecordLockBusy = errors.New("permission learning state lock is busy")

// Source is prompt/denied metadata. It never changes a pattern key.
type Source string

const (
	SourcePrompt Source = "prompt"
	SourceDenied Source = "denied"
)

type recordedPattern struct {
	Key       PatternKey `json:"key"`
	Event     Event      `json:"event"`
	Sources   []Source   `json:"sources"`
	FirstSeen time.Time  `json:"first_seen"`
	LastSeen  time.Time  `json:"last_seen"`
}

type recordedState struct {
	Version int                        `json:"version"`
	Records map[string]recordedPattern `json:"records"`
}

// RecordEvent records one sanitized pattern beneath the gate's authenticated
// root. A busy or broken store returns an error; the caller's gate decision is
// not part of this operation and must remain unchanged.
func RecordEvent(root *fsq.DeliveryRoot, event Event) error {
	if strings.TrimSpace(event.ProjectID) == "" {
		return fmt.Errorf("permission event has no project identity")
	}
	if root == nil {
		return fmt.Errorf("permission learning store is unavailable")
	}
	admission, err := zapgate.Admit(root.Base())
	if err != nil {
		return err
	}
	defer admission.Release()
	file, err := root.OpenLockFile(recordStateDir, "state.lock", 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	deadline := time.Now().Add(recordLockWait)
	for {
		held, err := lock.TryLock(file)
		if err != nil {
			return err
		}
		if held {
			break
		}
		if !time.Now().Before(deadline) {
			return errRecordLockBusy
		}
		time.Sleep(5 * time.Millisecond)
	}
	defer func() { _ = lock.Unlock(file) }()
	state, err := readRecordedState(root)
	if err != nil {
		return err
	}
	key := string(Key(event))
	event.Shape, event.Reason = "", ""
	source := SourcePrompt
	if event.Denied {
		source = SourceDenied
	}
	record, exists := state.Records[key]
	if exists && len(state.Records) < maxRecordedPatterns && record.Event.Shape == "" && record.Event.Reason == "" &&
		containsSource(record.Sources, source) && event.At.UTC().Sub(record.LastSeen) < repeatWriteInterval {
		return nil
	}
	if !exists {
		if len(state.Records) >= maxRecordedPatterns {
			dropOldestRecord(state.Records)
		}
		record = recordedPattern{Key: PatternKey(key), Event: event, FirstSeen: event.At.UTC()}
	}
	if !containsSource(record.Sources, source) {
		record.Sources = append(record.Sources, source)
		sort.Slice(record.Sources, func(i, j int) bool { return record.Sources[i] < record.Sources[j] })
	}
	record.Event = event
	record.LastSeen = event.At.UTC()
	state.Records[key] = record
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	_, err = root.WriteFileAtomic(recordStateDir, "state.json", data, 0o600)
	return err
}

func readRecordedState(root *fsq.DeliveryRoot) (recordedState, error) {
	state := recordedState{Version: 1, Records: map[string]recordedPattern{}}
	file, _, err := root.OpenRegularNoFollow(filepath.Join(recordStateDir, "state.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return recordedState{}, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxRecordedState+1))
	if err != nil {
		return recordedState{}, err
	}
	if len(data) > maxRecordedState {
		return recordedState{}, fmt.Errorf("permission learning state exceeds %d bytes", maxRecordedState)
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return recordedState{}, err
	}
	if state.Version != 1 || state.Records == nil || len(state.Records) > maxRecordedPatterns {
		return recordedState{}, fmt.Errorf("invalid permission learning state")
	}
	for key, record := range state.Records {
		if record.Key != PatternKey(key) || len(record.Sources) == 0 {
			return recordedState{}, fmt.Errorf("invalid permission learning record")
		}
	}
	return state, nil
}

func dropOldestRecord(records map[string]recordedPattern) {
	var oldest string
	for key, record := range records {
		if oldest == "" || record.LastSeen.Before(records[oldest].LastSeen) ||
			record.LastSeen.Equal(records[oldest].LastSeen) && key < oldest {
			oldest = key
		}
	}
	delete(records, oldest)
}

func containsSource(sources []Source, want Source) bool {
	for _, source := range sources {
		if source == want {
			return true
		}
	}
	return false
}
