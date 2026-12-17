package permlearn

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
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
	maxRecordedState    = 4 << 20
	recordLockWait      = 200 * time.Millisecond
	repeatWriteInterval = 24 * time.Hour
	recordStateDir      = "extensions/permlearn"
	maxOpenQuestions    = 3
)

var (
	ErrRecordLockBusy = errors.New("permission learning state lock is busy")
	errStoreFull      = errors.New("no evictable permission learning records")
)

// Source is prompt/denied metadata. It never changes a pattern key.
type Source string

const (
	SourcePrompt Source = "prompt"
	SourceDenied Source = "denied"
)

type recordedPattern struct {
	Key           PatternKey `json:"key"`
	Event         Event      `json:"event"`
	Sources       []Source   `json:"sources"`
	FirstSeen     time.Time  `json:"first_seen"`
	LastSeen      time.Time  `json:"last_seen"`
	Status        Status     `json:"status,omitempty"`
	Published     bool       `json:"published,omitempty"`
	Question      *Question  `json:"question,omitempty"`
	SuppressUntil time.Time  `json:"suppress_until,omitempty"`
	PhoneClosed   bool       `json:"phone_closed,omitempty"`
	ClosePending  bool       `json:"close_pending,omitempty"`
	Decision      *Decision  `json:"decision,omitempty"`
}

// Question is the stable decision-question identity committed before publication.
type Question struct {
	ID          string    `json:"id"`
	Thread      string    `json:"thread"`
	From        string    `json:"from"`
	Digest      string    `json:"digest"`
	Created     time.Time `json:"created"`
	PublishedAt time.Time `json:"published_at,omitempty"`
	// AutoAllowRule is the exact owner-visible prose eligible for application.
	// Questions committed before this field existed remain remembered-only.
	AutoAllowRule string `json:"auto_allow_rule,omitempty"`
	// SettingsPath is the verified final target visible to the owner. SettingsVia
	// records the original settings.json link when it differs. Apply and forget
	// resolve that link again and refuse any target change.
	SettingsPath     string                 `json:"settings_path,omitempty"`
	SettingsVia      string                 `json:"settings_via,omitempty"`
	SettingsIdentity *AutoAllowFileIdentity `json:"settings_identity,omitempty"`
}

func questionOpen(record recordedPattern) bool {
	return record.Status == Pending && record.Question != nil && record.SuppressUntil.IsZero()
}

// PatternState is one recorded pattern and its first owner decision, if any.
type PatternState = recordedPattern

// Status is the durable learning-question state.
type Status string

const (
	Pending Status = "pending"
	Decided Status = "decided"
)

type recordedState struct {
	Version int                        `json:"version"`
	Records map[string]recordedPattern `json:"records"`
}

func withRecordedLock(root *fsq.DeliveryRoot, apply func() error) error {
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
			return ErrRecordLockBusy
		}
		time.Sleep(5 * time.Millisecond)
	}
	defer func() { _ = lock.Unlock(file) }()
	return apply()
}

func updateRecordedState(root *fsq.DeliveryRoot, protect PatternKey, apply func(*recordedState) (bool, error)) ([]PatternKey, error) {
	var evicted []PatternKey
	err := withRecordedLock(root, func() error {
		state, err := readRecordedState(root)
		if err != nil {
			return err
		}
		write, err := apply(&state)
		if err != nil || !write {
			return err
		}
		for {
			if err := validateRecordedState(state); err != nil {
				return err
			}
			data, err := json.Marshal(state)
			if err != nil {
				return err
			}
			if len(data) <= maxRecordedState {
				_, err = root.WriteFileAtomic(recordStateDir, "state.json", data, 0o600)
				return err
			}
			dropped := dropOldestRecord(state.Records, protect)
			if dropped == "" {
				return errStoreFull
			}
			evicted = append(evicted, dropped)
		}
	})
	return evicted, err
}

// RecordEvent records one sanitized pattern beneath the gate's authenticated
// root. A busy or broken store returns an error; the caller's gate decision is
// not part of this operation and must remain unchanged.
func RecordEvent(root *fsq.DeliveryRoot, event Event) ([]PatternKey, error) {
	if strings.TrimSpace(event.ProjectID) == "" {
		return nil, fmt.Errorf("permission event has no project identity")
	}
	key := string(Key(event))
	var evicted []PatternKey
	sizeEvicted, err := updateRecordedState(root, PatternKey(key), func(state *recordedState) (bool, error) {
		if !event.exactnessSet {
			event.ActionExact = autoAllowText(event.Shape) == autoAllowText(event.Part)
		}
		if event.Risk == RiskUnknown {
			event.ActionExact = false
		}
		event.Shape, event.Reason = "", ""
		source := SourcePrompt
		if event.Denied {
			source = SourceDenied
		}
		record, exists := state.Records[key]
		if exists {
			event.ActionExact = event.ActionExact && record.Event.ActionExact
		}
		if exists && len(state.Records) < maxRecordedPatterns && record.Event.Shape == "" && record.Event.Reason == "" &&
			record.Event.ActionExact == event.ActionExact && containsSource(record.Sources, source) && event.At.UTC().Sub(record.LastSeen) < repeatWriteInterval {
			return false, nil
		}
		if !exists {
			if len(state.Records) >= maxRecordedPatterns {
				dropped := dropOldestRecord(state.Records, PatternKey(key))
				if dropped == "" {
					return false, errStoreFull
				}
				evicted = append(evicted, dropped)
			}
			record = recordedPattern{Key: PatternKey(key), Event: event, FirstSeen: event.At.UTC(), Status: Pending}
		}
		if !containsSource(record.Sources, source) {
			record.Sources = append(record.Sources, source)
			sort.Slice(record.Sources, func(i, j int) bool { return record.Sources[i] < record.Sources[j] })
		}
		record.Event = event
		record.LastSeen = event.At.UTC()
		state.Records[key] = record
		return true, nil
	})
	evicted = append(evicted, sizeEvicted...)
	return evicted, err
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
	if err := validateRecordedState(state); err != nil {
		return recordedState{}, err
	}
	return state, nil
}

func validateRecordedState(state recordedState) error {
	if state.Version != 1 || state.Records == nil || len(state.Records) > maxRecordedPatterns {
		return fmt.Errorf("invalid permission learning state")
	}
	openQuestions := 0
	for key, record := range state.Records {
		if record.Status == "" {
			record.Status = Pending
			state.Records[key] = record
		}
		if record.Key != PatternKey(key) || len(record.Sources) == 0 || record.Status != Pending && record.Status != Decided {
			return fmt.Errorf("invalid permission learning record")
		}
		if record.Status == Pending && record.Decision != nil {
			return fmt.Errorf("pending permission pattern has a decision")
		}
		if questionOpen(record) {
			openQuestions++
			if openQuestions > maxOpenQuestions {
				return fmt.Errorf("too many open permission learning questions")
			}
		}
		if record.Question != nil {
			if !validMessageID(record.Question.ID) || record.Question.Thread == "" || fsq.ValidateHandle(record.Question.From) != nil ||
				!validDigest(record.Question.Digest) || record.Question.Created.IsZero() ||
				record.Published && record.Question.PublishedAt.IsZero() || !record.Published && !record.Question.PublishedAt.IsZero() {
				return fmt.Errorf("invalid permission learning question")
			}
			if record.Question.SettingsPath != "" && !ValidAutoAllowQuestionSettings(record.Question.SettingsPath, record.Question.SettingsVia) ||
				record.Question.AutoAllowRule == "" && (record.Question.SettingsPath != "" || record.Question.SettingsVia != "" || record.Question.SettingsIdentity != nil) {
				return fmt.Errorf("invalid auto-mode settings path")
			}
			if record.Question.AutoAllowRule != "" &&
				(!ValidAutoAllowRule(record.Question.AutoAllowRule) || !ValidAutoAllowQuestionSettings(record.Question.SettingsPath, record.Question.SettingsVia) || record.Question.SettingsIdentity == nil || len(Offered(Class(record.Event))) == 1) {
				return fmt.Errorf("invalid auto-mode question rule")
			}
		} else if record.Published {
			return fmt.Errorf("published permission pattern has no question")
		}
		if record.Published && !record.SuppressUntil.IsZero() {
			return fmt.Errorf("published permission pattern is suppressed")
		}
		if record.Status == Decided {
			if record.Decision == nil || record.Decision.Key != record.Key {
				return fmt.Errorf("decided permission pattern has no decision")
			}
			if err := validateDecision(*record.Decision); err != nil {
				return err
			}
			if !kindOffered(record.Event, record.Decision.Kind) {
				return fmt.Errorf("decision was not offered for this risk class")
			}
			decision := record.Decision
			if decision.AutoAllowRule != "" && (decision.Kind != KindWrite || decision.Proof.OptionLabel != WriteDecisionLabel() || record.Question == nil ||
				decision.AutoAllowRule != record.Question.AutoAllowRule || !ValidAutoAllowQuestionSettings(record.Question.SettingsPath, record.Question.SettingsVia) ||
				decision.Applied && decision.SettingsIdentity == nil) {
				return fmt.Errorf("auto-mode decision does not match its question")
			}
			if decision.AutoAllowRule == "" && (decision.Applied || decision.RuleAdded || decision.RuleWritePending || decision.RuleAddIntent || decision.AutoAllowForgotten || decision.SettingsIdentity != nil) ||
				decision.Applied && (decision.RuleWritePending || decision.RuleAddIntent) || decision.AutoAllowForgotten && (decision.Applied || decision.RuleWritePending || decision.RuleAddIntent) {
				return fmt.Errorf("invalid auto-mode application state")
			}
			proof := record.Decision.Proof
			questionProof := proof.Channel == "buzz" || proof.Channel == "board" || proof.Channel == "terminal" && proof.QuestionID != ""
			if questionProof && (record.Question == nil || !record.Published || proof.QuestionID != record.Question.ID) {
				return fmt.Errorf("owner question decision does not match its question")
			}
			if questionProof && proof.Channel != "buzz" && proof.QuestionDigest != record.Question.Digest {
				return fmt.Errorf("owner question decision digest does not match its question")
			}
		}
	}
	return nil
}

func dropOldestRecord(records map[string]recordedPattern, protect PatternKey) PatternKey {
	oldestPending, oldestDecided := "", ""
	for key, record := range records {
		if PatternKey(key) == protect ||
			record.Decision != nil && record.Decision.AutoAllowRule != "" && !record.Decision.AutoAllowForgotten {
			continue
		}
		if record.Status == Decided {
			if oldestDecided == "" || record.LastSeen.Before(records[oldestDecided].LastSeen) ||
				record.LastSeen.Equal(records[oldestDecided].LastSeen) && key < oldestDecided {
				oldestDecided = key
			}
			continue
		}
		if questionOpen(record) || record.ClosePending {
			continue
		}
		if oldestPending == "" || record.LastSeen.Before(records[oldestPending].LastSeen) ||
			record.LastSeen.Equal(records[oldestPending].LastSeen) && key < oldestPending {
			oldestPending = key
		}
	}
	oldest := oldestPending
	if oldest == "" {
		oldest = oldestDecided
	}
	if oldest != "" {
		delete(records, oldest)
	}
	return PatternKey(oldest)
}

// LogEvictions emits one digest-only diagnostic for every evicted key.
func LogEvictions(evicted []PatternKey) {
	for _, key := range evicted {
		fmt.Fprintf(os.Stderr, "permission learning: evicted %x\n", sha256.Sum256([]byte(key)))
	}
}

func containsSource(sources []Source, want Source) bool {
	for _, source := range sources {
		if source == want {
			return true
		}
	}
	return false
}
