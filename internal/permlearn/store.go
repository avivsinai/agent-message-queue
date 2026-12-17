package permlearn

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"reflect"
	"sort"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
)

var (
	ErrDecisionExists  = errors.New("permission pattern already has a different decision")
	ErrInvalidDecision = errors.New("invalid permission decision")
)

const ownerDecisionClockSkew = 5 * time.Minute

// Store reads patterns and records owner-terminal block decisions beneath one
// authenticated AMQ home. Events and decisions share the same lock and file.
type Store struct {
	root *fsq.DeliveryRoot
}

// OpenStore opens an existing AMQ home. It never accepts a symlinked home.
func OpenStore(home string) (*Store, error) {
	root, err := gateconfig.OpenNativeRoot(amqhome.Under(home))
	if err != nil {
		return nil, err
	}
	return &Store{root: root}, nil
}

// StoreFromRoot adopts one authenticated queue-root capability. Closing the
// store closes that capability.
func StoreFromRoot(root *fsq.DeliveryRoot) *Store {
	return &Store{root: root}
}

func (s *Store) Close() error {
	if s == nil || s.root == nil {
		return nil
	}
	return s.root.Close()
}

// CloseQuestion withdraws a published phone ask through this store's root.
func (s *Store) CloseQuestion(question Question, reason string) error {
	if s == nil || s.root == nil {
		return fmt.Errorf("permission learning store is unavailable")
	}
	if err := CloseQuestion(s.root, question, reason); err != nil {
		return err
	}
	return SuppressQuestionAfterClose(s.root, question.ID, time.Now().UTC())
}

// List returns all records in stable key order without creating state or lock files.
func (s *Store) List() ([]PatternState, error) {
	state, err := readRecordedState(s.root)
	if err != nil {
		return nil, err
	}
	out := make([]PatternState, 0, len(state.Records))
	for _, record := range state.Records {
		out = append(out, record)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// Show returns one record without creating state or lock files.
func (s *Store) Show(key PatternKey) (PatternState, error) {
	state, err := readRecordedState(s.root)
	if err != nil {
		return PatternState{}, err
	}
	record, ok := state.Records[string(key)]
	if !ok {
		return PatternState{}, fs.ErrNotExist
	}
	return record, nil
}

// Seen returns the first decision for a key, if one exists.
func (s *Store) Seen(key PatternKey) (Decision, bool, error) {
	record, err := s.Show(key)
	if err != nil {
		return Decision{}, false, err
	}
	if record.Status != Decided || record.Decision == nil {
		return Decision{}, false, nil
	}
	return *record.Decision, true, nil
}

// Record applies the first verified owner decision. It never claims that a
// settings fix, allow, or tool was applied.
func (s *Store) Record(decision Decision) error {
	if decision.Applied || decision.RuleAdded || decision.RuleWritePending || decision.RuleAddIntent || decision.AutoAllowForgotten || decision.AutoAllowRule != "" {
		return ErrInvalidDecision
	}
	decision.At = decision.At.UTC().Round(0)
	if decision.At.After(time.Now().Add(ownerDecisionClockSkew)) {
		return ErrInvalidDecision
	}
	if err := validateDecision(decision); err != nil {
		return err
	}
	evicted, err := updateRecordedState(s.root, decision.Key, func(state *recordedState) (bool, error) {
		return applyDecision(state, decision.Key, decision)
	})
	if err == nil {
		LogEvictions(evicted)
	}
	return err
}

func applyDecision(state *recordedState, key PatternKey, decision Decision) (bool, error) {
	record, ok := state.Records[string(key)]
	if !ok {
		return false, fs.ErrNotExist
	}
	if record.Decision != nil {
		existing := *record.Decision
		existing.At = existing.At.UTC().Round(0)
		if existing.Key == decision.Key && existing.Kind == decision.Kind && existing.At.Equal(decision.At) &&
			reflect.DeepEqual(existing.Proof, decision.Proof) {
			return false, nil
		}
		return false, ErrDecisionExists
	}
	if !kindOffered(record.Event, decision.Kind) {
		return false, ErrInvalidDecision
	}
	copy := decision
	if decision.Proof.Channel == "buzz" || decision.Proof.Channel == "board" {
		if record.Status != Pending || record.Question == nil || !record.Published ||
			record.Question.ID != decision.Proof.QuestionID || decision.At.Before(record.Question.PublishedAt) {
			return false, ErrInvalidDecision
		}
	}
	if decision.Proof.Channel == "board" {
		if record.Question.Digest != decision.Proof.QuestionDigest {
			return false, ErrInvalidDecision
		}
	}
	if decision.Proof.Channel == "buzz" {
		for _, other := range state.Records {
			if other.Key != record.Key && other.Decision != nil &&
				(other.Decision.Proof.EventID == decision.Proof.EventID || other.Decision.Proof.AnswerMessageID == decision.Proof.AnswerMessageID) {
				return false, ErrInvalidDecision
			}
		}
	}
	record.Decision = &copy
	record.Status = Decided
	record.SuppressUntil = time.Time{}
	if decision.At.After(record.LastSeen) {
		record.LastSeen = decision.At
	}
	state.Records[string(key)] = record
	return true, nil
}

func validateDecision(decision Decision) error {
	label, ok := DecisionLabel(decision.Kind)
	if decision.Key == "" || !ok || decision.At.IsZero() || decision.Applied && decision.AutoAllowRule == "" ||
		decision.AutoAllowRule != "" && decision.Kind != KindWrite {
		return ErrInvalidDecision
	}
	switch decision.Proof.Channel {
	case "terminal":
		if decision.Kind != KindBlock || decision.Proof.QuestionID != "" || decision.Proof.QuestionDigest != "" ||
			decision.Proof.OptionLabel != "" || decision.Proof.AnswerMessageID != "" || decision.Proof.EventID != "" {
			return ErrInvalidDecision
		}
	case "board":
		labelOK := decision.Proof.OptionLabel == LabelBlock || decision.Proof.OptionLabel == labelBlockNew
		if decision.Kind != KindBlock || !labelOK ||
			!validMessageID(decision.Proof.QuestionID) || !validDigest(decision.Proof.QuestionDigest) ||
			decision.Proof.AnswerMessageID != "" || decision.Proof.EventID != "" {
			return ErrInvalidDecision
		}
	case "buzz":
		labelOK := decision.Proof.OptionLabel == label || decision.Kind == KindAllow && decision.Proof.OptionLabel == LabelAllow ||
			decision.Kind == KindBlock && (decision.Proof.OptionLabel == legacyLabelBlock || decision.Proof.OptionLabel == labelBlockNew)
		if decision.Kind == KindWrite {
			labelOK = decision.AutoAllowRule != "" && decision.Proof.OptionLabel == WriteDecisionLabel()
		}
		if !labelOK || !validMessageID(decision.Proof.QuestionID) ||
			!validDigest(decision.Proof.QuestionDigest) || !validMessageID(decision.Proof.AnswerMessageID) ||
			!validDigest(decision.Proof.EventID) {
			return ErrInvalidDecision
		}
	default:
		return ErrInvalidDecision
	}
	return nil
}

// Reset preserves the current file, even when corrupt, and then removes it.
// Only an owner-terminal CLI caller should invoke it.
func (s *Store) Reset(now time.Time) (bool, error) {
	return s.ResetKeeping(nil, now)
}

// ResetKeeping preserves the pre-reset bytes and removes every record except
// the named lifecycle records that still need owner reconciliation.
func (s *Store) ResetKeeping(keep map[PatternKey]bool, now time.Time) (bool, error) {
	if now.IsZero() {
		return false, fmt.Errorf("permission learning reset requires a time")
	}
	file, _, err := s.root.OpenRegularNoFollow(filepath.Join(recordStateDir, "state.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_ = file.Close()
	return true, withRecordedLock(s.root, func() error {
		file, _, err := s.root.OpenRegularNoFollow(filepath.Join(recordStateDir, "state.json"))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()
		raw, err := io.ReadAll(io.LimitReader(file, maxRecordedState+1))
		if err != nil {
			return err
		}
		if len(raw) > maxRecordedState {
			return fmt.Errorf("permission learning state exceeds %d bytes", maxRecordedState)
		}
		name := "state.json.bad-" + now.UTC().Format("20060102T150405.000000000Z")
		if _, err := s.root.WriteFileExclusive(recordStateDir, name, raw, 0o600); err != nil {
			return err
		}
		var state recordedState
		if err := json.Unmarshal(raw, &state); err != nil {
			if len(keep) == 0 {
				return s.root.Remove(filepath.Join(recordStateDir, "state.json"))
			}
			return err
		}
		if err := validateRecordedState(state); err != nil {
			if len(keep) == 0 {
				return s.root.Remove(filepath.Join(recordStateDir, "state.json"))
			}
			return err
		}
		for key, record := range state.Records {
			liveRule := record.Decision != nil && record.Decision.AutoAllowRule != "" && !record.Decision.AutoAllowForgotten
			if !keep[record.Key] && !liveRule {
				delete(state.Records, key)
			}
		}
		if len(state.Records) == 0 {
			return s.root.Remove(filepath.Join(recordStateDir, "state.json"))
		}
		data, err := json.Marshal(state)
		if err != nil {
			return err
		}
		if len(data) > maxRecordedState {
			return fmt.Errorf("permission learning state exceeds %d bytes", maxRecordedState)
		}
		_, err = s.root.WriteFileAtomic(recordStateDir, "state.json", data, 0o600)
		return err
	})
}
