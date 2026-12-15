package permlearn

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	ReaskDelay                  = 7 * 24 * time.Hour
	QuestionLease               = thread.DefaultObligationMaxAge
	maxLearningQuestionPhoneLen = 3000
)

// SHORTCUT: enable the new consent shape after deployed answer and state readers accept its labels, kinds, proof, and summaries.
var learningConsentWireEnabled = false

// AutoAllowConsentEnabled reports whether the new consent labels, kinds,
// proof, and settings lifecycle may be emitted to deployed readers.
func AutoAllowConsentEnabled() bool { return learningConsentWireEnabled }

// SetAutoAllowConsentEnabledForTest changes the rollout gate for a test that
// exercises the later write lifecycle and returns its restore function.
func SetAutoAllowConsentEnabledForTest(enabled bool) (restore func()) {
	previous := learningConsentWireEnabled
	learningConsentWireEnabled = enabled
	return func() { learningConsentWireEnabled = previous }
}

// Publish commits one stable decision-question identity before delivering it.
// Repeating the same event reconciles that identity and never opens a second ask.
// SHORTCUT: this adds one full-state read and lock (bounded at 1,000 records
// and 4 MiB) after RecordEvent; merge those transactions if hook latency matters.
func Publish(root *fsq.DeliveryRoot, actor string, event Event, now time.Time, settingsPath string) error {
	return PublishWithSettings(root, actor, event, now, settingsPath, "")
}

// PublishWithSettings binds the final target and, when present, its original link.
func PublishWithSettings(root *fsq.DeliveryRoot, actor string, event Event, now time.Time, settingsPath, settingsVia string) error {
	question, data, ok, err := prepareQuestion(root, actor, event, now, settingsPath, settingsVia)
	if err != nil || !ok {
		return err
	}
	return publishPrepared(root, question, data, now)
}

func prepareQuestion(root *fsq.DeliveryRoot, actor string, event Event, now time.Time, settingsPath, settingsVia string) (Question, []byte, bool, error) {
	if root == nil || fsq.ValidateHandle(actor) != nil || now.IsZero() {
		return Question{}, nil, false, fmt.Errorf("permission learning publisher is unavailable")
	}
	key := Key(event)
	var question Question
	var data []byte
	var expired []Question
	_, err := updateRecordedState(root, key, func(state *recordedState) (bool, error) {
		for otherKey, other := range state.Records {
			if other.Status != Pending || other.Question == nil {
				continue
			}
			if other.ClosePending {
				expired = append(expired, *other.Question)
				continue
			}
			if !questionOpen(other) || !now.After(other.Question.Created.Add(QuestionLease)) {
				continue
			}
			other.Published = false
			other.Question.PublishedAt = time.Time{}
			other.SuppressUntil = now.UTC().Add(ReaskDelay)
			other.PhoneClosed = true
			other.ClosePending = true
			state.Records[otherKey] = other
			expired = append(expired, *other.Question)
		}
		record, exists := state.Records[string(key)]
		if !exists || record.Status != Pending || record.Published || record.ClosePending || record.SuppressUntil.After(now) || len(Offered(Class(record.Event))) == 1 {
			return len(expired) > 0, nil
		}
		open := 0
		for otherKey, other := range state.Records {
			if otherKey != string(key) && questionOpen(other) {
				open++
			}
		}
		if open >= maxOpenQuestions {
			return len(expired) > 0, nil
		}
		createdQuestion := false
		if record.Question == nil || !record.SuppressUntil.IsZero() {
			id, err := format.NewMessageID(now)
			if err != nil {
				return false, err
			}
			digest := sha256.Sum256([]byte(key))
			record.Question = &Question{ID: id, Thread: "permlearn/" + hex.EncodeToString(digest[:]), From: actor, Created: now.UTC()}
			createdQuestion = true
			record.PhoneClosed = false
			record.ClosePending = false
		}
		if record.Question.AutoAllowRule == "" && !record.Published && len(Offered(Class(record.Event))) > 1 {
			bindRule := createdQuestion
			if !bindRule {
				exists, known := questionFilePresence(root, record.Question.ID)
				bindRule = known && !exists
			}
			if bindRule {
				if rule, ruleErr := AutoAllowRule(record.Event); ruleErr == nil && ValidAutoAllowQuestionSettings(settingsPath, settingsVia) {
					if identity, identityErr := AutoAllowSettingsIdentity(settingsPath); identityErr == nil {
						record.Question.AutoAllowRule = rule
						record.Question.SettingsPath = filepath.Clean(settingsPath)
						record.Question.SettingsVia = filepath.Clean(settingsVia)
						if settingsVia == "" {
							record.Question.SettingsVia = ""
						}
						record.Question.SettingsIdentity = &identity
					}
				}
			}
		}
		record.SuppressUntil = time.Time{}
		if record.Question.AutoAllowRule != "" && !learningConsentWireEnabled {
			clearAutoAllowQuestion(record.Question)
		}
		candidate, err := questionMessage(record, Class(event))
		if err != nil {
			return false, err
		}
		redigest := record.Question.Digest == ""
		if !redigest && !record.Published {
			exists, known := questionFilePresence(root, record.Question.ID)
			redigest = known && !exists
		}
		if redigest && record.Question.AutoAllowRule != "" {
			phoneLen, sizeErr := learningQuestionPhoneLen(candidate)
			if sizeErr != nil {
				return false, sizeErr
			}
			if phoneLen > maxLearningQuestionPhoneLen {
				clearAutoAllowQuestion(record.Question)
				candidate, err = questionMessage(record, Class(event))
				if err != nil {
					return false, err
				}
			}
		}
		if redigest {
			digest := sha256.Sum256(candidate)
			record.Question.Digest = hex.EncodeToString(digest[:])
		}
		state.Records[string(key)] = record
		question, data = *record.Question, candidate
		return true, nil
	})
	err = closeExpiredQuestions(root, expired, err)
	return question, data, data != nil, err
}

func closeExpiredQuestions(root *fsq.DeliveryRoot, expired []Question, err error) error {
	if err != nil {
		return err
	}
	for _, question := range expired {
		if closeErr := CloseQuestion(root, question, "The learning question lease expired."); closeErr != nil {
			err = errors.Join(err, closeErr)
		} else if markErr := markQuestionCloseDelivered(root, question.ID); markErr != nil {
			err = errors.Join(err, markErr)
		}
	}
	return err
}

func markQuestionCloseDelivered(root *fsq.DeliveryRoot, questionID string) error {
	_, err := updateRecordedState(root, "", func(state *recordedState) (bool, error) {
		for key, record := range state.Records {
			if record.Question == nil || record.Question.ID != questionID || !record.ClosePending {
				continue
			}
			record.ClosePending = false
			state.Records[key] = record
			return true, nil
		}
		return false, nil
	})
	return err
}

func learningQuestionPhoneLen(data []byte) (int, error) {
	message, err := format.ParseMessage(data)
	if err != nil {
		return 0, err
	}
	decision, ok, err := format.ParseDecision(message.Header.Context)
	if err != nil || !ok {
		return 0, fmt.Errorf("permission learning decision is missing")
	}
	// The phone also renders the actor, subject, recommended answer, rationale,
	// and answer instructions. Reserve 256 bytes for those fixed and short fields.
	size := len(strings.TrimSpace(message.Body)) + len(message.Header.Subject) + 256 + len("Options:\n")
	for i, option := range decision.Options {
		size += len(fmt.Sprintf("%d. %s", i+1, option.Label)) + 1
		if option.Summary != "" {
			size += 2 + len(option.Summary)
		}
	}
	if decision.Recommended != "" {
		size += len("Recommended: \n") + len(decision.Recommended)
	}
	if decision.Why != "" {
		size += len("Why: \n") + len(decision.Why)
	}
	return size, nil
}

func clearAutoAllowQuestion(question *Question) {
	question.AutoAllowRule = ""
	question.SettingsPath = ""
	question.SettingsVia = ""
	question.SettingsIdentity = nil
}

func settingsIdentityText(question *Question) string {
	if question != nil && question.SettingsIdentity != nil {
		return "\nSettings file identity: " + question.SettingsIdentity.Digest()
	}
	return ""
}

func settingsViaText(question *Question) string {
	if question != nil && question.SettingsVia != "" {
		return "\nvia " + question.SettingsVia
	}
	return ""
}

func questionMessage(record recordedPattern, class RiskClass) ([]byte, error) {
	question := record.Question
	if question == nil {
		return nil, fmt.Errorf("permission learning question is missing")
	}
	if question.AutoAllowRule != "" && question.SettingsIdentity == nil {
		return nil, fmt.Errorf("permission learning settings identity is missing")
	}
	part := record.Event.Part
	if part == "" {
		part = record.Event.Tool
	}
	body := "A repeated permission pattern needs a learning decision.\n\nPattern: " + part +
		"\nRisk: " + string(class) + "\n"
	var options []format.DecisionOption
	recommended, why := LabelBlock, "The choice is remembered without changing settings."
	if question.AutoAllowRule == "" {
		// Match the released question exactly while answer and state readers are mixed.
		options = make([]format.DecisionOption, 0, 4)
		for _, kind := range Offered(class) {
			label, _ := DecisionLabel(kind)
			summary := "Remembered only. No settings change now."
			if kind == KindBlock {
				summary = "Keep this pattern blocked."
			}
			options = append(options, format.DecisionOption{Label: label, Summary: summary})
		}
		body += "\nNo settings change now. A later AMQ update can apply remembered choices. The current permission result does not change.\n"
	} else {
		options = []format.DecisionOption{
			{Label: labelRememberNew, Summary: "Default. Record the choice and write no settings."},
			{Label: WriteDecisionLabel(), Summary: WriteDecisionSummary(question)},
			{Label: labelBlockNew, Summary: "Deny. Write no settings."},
		}
		recommended = labelRememberNew
		why = "Remember only is the default. Settings change requires the separate explicit write option."
		body += "\nRemember only is the default and writes no settings. Deny writes no settings.\n" +
			"\nProposed auto-mode rule: " + question.AutoAllowRule +
			"\nUser settings file: " + question.SettingsPath +
			settingsViaText(question) + settingsIdentityText(question) +
			"\n\nOnly the explicit Remember and write option writes this exact rule. It is user-wide, persistent classifier prose, " +
			"not an enforced project boundary. Ordinary permissions and managed denies still apply. The current permission result does not change.\n"
	}
	message := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: question.ID, From: question.From, To: []string{thread.HumanHandle},
		Thread: question.Thread, Subject: "Permission learning: " + string(class), Created: question.Created.UTC().Format(time.RFC3339Nano),
		Kind: format.KindQuestion, Priority: format.PriorityNormal, Notify: format.NotifyWake, Labels: []string{"permlearn"},
		Context: map[string]any{
			format.TaskRefKey:  question.Thread,
			format.DecisionKey: format.Decision{Options: options, Recommended: recommended, Blocking: false, Door: format.DoorTwoWay, Why: why},
		},
	}, Body: body}
	return message.Marshal()
}

func publishPrepared(root *fsq.DeliveryRoot, question Question, data []byte, _ time.Time) error {
	if err := deliverQuestion(root, question, data); err != nil {
		if exists, known := questionFilePresence(root, question.ID); known && !exists {
			return errors.Join(err, clearQuestionReservation(root, question.ID))
		}
		return err
	}
	missing, closeDecided, alreadyClosed := false, false, false
	_, err := updateRecordedState(root, "", func(state *recordedState) (bool, error) {
		for key, record := range state.Records {
			if record.Question == nil || record.Question.ID != question.ID {
				continue
			}
			if record.PhoneClosed && record.Status == Pending && !record.Published {
				alreadyClosed = true
				return false, nil
			}
			if record.Status == Pending {
				record.Published = true
				record.Question.PublishedAt = record.Question.Created
				state.Records[key] = record
				return true, nil
			}
			closeDecided = !record.Published
			return false, nil
		}
		missing = true
		return false, nil
	})
	if missing {
		return CloseQuestion(root, question, "The learning record was evicted before publication completed.")
	}
	if err == nil && alreadyClosed {
		return nil
	}
	if err == nil && closeDecided {
		return CloseQuestion(root, question, "The owner answered before publication completed.")
	}
	return err
}

func questionFilePresence(root *fsq.DeliveryRoot, id string) (exists, known bool) {
	for _, folder := range []string{"new", "cur"} {
		_, err := root.ReadFile("agents/" + thread.HumanHandle + "/inbox/" + folder + "/" + id + ".md")
		if err == nil {
			return true, true
		}
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return false, false
		}
	}
	return false, true
}

func clearQuestionReservation(root *fsq.DeliveryRoot, id string) error {
	_, err := updateRecordedState(root, "", func(state *recordedState) (bool, error) {
		for key, record := range state.Records {
			if record.Status != Pending || record.Published || record.Question == nil || record.Question.ID != id {
				continue
			}
			record.Question = nil
			record.SuppressUntil = time.Time{}
			record.PhoneClosed = false
			state.Records[key] = record
			return true, nil
		}
		return false, nil
	})
	return err
}

func deliverQuestion(root *fsq.DeliveryRoot, question Question, data []byte) error {
	name := question.ID + ".md"
	_, err := instruction.DeliverToInboxes(root, []string{thread.HumanHandle}, name, data)
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	for _, folder := range []string{"new", "cur"} {
		existing, readErr := root.ReadFile("agents/" + thread.HumanHandle + "/inbox/" + folder + "/" + name)
		if readErr == nil {
			digest := sha256.Sum256(existing)
			if hex.EncodeToString(digest[:]) == question.Digest {
				return nil
			}
		}
	}
	return fmt.Errorf("permission learning question identity changed")
}

func closeQuestionID(questionID string) (string, error) {
	if !validMessageID(questionID) {
		return "", fmt.Errorf("permission learning question identity is invalid")
	}
	separator := strings.LastIndex(questionID, "_")
	if separator <= 0 {
		return "", fmt.Errorf("permission learning question identity is invalid")
	}
	digest := sha256.Sum256([]byte("permlearn-close\x00" + questionID))
	return questionID[:separator+1] + hex.EncodeToString(digest[:])[:8], nil
}

// CloseQuestion withdraws one published learning ask through the ordinary
// settled-through decision marker. One deterministic close ID makes retries
// and concurrent publishers idempotent. It grants no permission by itself.
func CloseQuestion(root *fsq.DeliveryRoot, question Question, reason string) error {
	id, err := closeQuestionID(question.ID)
	if err != nil {
		return err
	}
	if exists, known := questionFilePresence(root, id); known && exists {
		return nil
	} else if !known {
		return fmt.Errorf("permission learning close state is unreadable")
	}
	message := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: id, From: question.From, To: []string{thread.HumanHandle},
		Thread: question.Thread, Subject: "Permission learning question closed", Created: time.Now().UTC().Format(time.RFC3339Nano),
		Kind: format.KindDecision, Priority: format.PriorityLow, Notify: format.NotifyPassive,
		Labels: []string{thread.SettledThrough}, Refs: []string{question.ID}, Context: map[string]any{"settlement_reason": reason},
	}, Body: reason + "\n"}
	data, err := message.Marshal()
	if err != nil {
		return err
	}
	_, err = instruction.DeliverToInboxes(root, []string{thread.HumanHandle}, id+".md", data)
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	if exists, known := questionFilePresence(root, id); known && exists {
		return nil
	}
	return fmt.Errorf("permission learning close delivery is uncertain")
}

// SuppressQuestionAfterClose records that the phone question already closed.
func SuppressQuestionAfterClose(root *fsq.DeliveryRoot, questionID string, now time.Time) error {
	return suppressQuestion(root, questionID, now, true)
}

func suppressQuestion(root *fsq.DeliveryRoot, questionID string, now time.Time, phoneClosed bool) error {
	_, err := updateRecordedState(root, "", func(state *recordedState) (bool, error) {
		for key, record := range state.Records {
			if record.Question == nil || record.Question.ID != questionID || record.Status != Pending {
				continue
			}
			record.Published = false
			record.Question.PublishedAt = time.Time{}
			record.SuppressUntil = now.UTC().Add(ReaskDelay)
			record.PhoneClosed = phoneClosed
			record.ClosePending = false
			state.Records[key] = record
			return true, nil
		}
		return false, nil
	})
	return err
}

func decisionKindForLabel(question *Question, label string) (Kind, bool) {
	if question != nil && question.AutoAllowRule != "" && label == WriteDecisionLabel() {
		return KindWrite, true
	}
	switch label {
	case LabelRemember:
		return KindAllow, true
	case labelRememberNew:
		return kindRememberNew, true
	case LabelBlock, labelBlockNew:
		return KindBlock, true
	case LabelTool:
		return KindTool, true
	case LabelTeach:
		return KindTeach, true
	default:
		return "", false
	}
}

// RecordPhoneDecision consumes one delivered decision-question claim. The
// existing signed-reply verifier remains the only verifier; this function binds
// its proof to the stored question.
func RecordPhoneDecision(root *fsq.DeliveryRoot, questionID, answerID, eventID, label, digest string, at time.Time) error {
	digest = strings.TrimPrefix(digest, "sha256:")
	at = at.UTC().Round(0)
	if at.After(time.Now().Add(ownerDecisionClockSkew)) {
		return ErrInvalidDecision
	}
	evicted, err := updateRecordedState(root, "", func(state *recordedState) (bool, error) {
		key := PatternKey("")
		for candidate, record := range state.Records {
			if record.Question == nil || record.Question.ID != questionID {
				continue
			}
			if key != "" {
				return false, ErrInvalidDecision
			}
			key = PatternKey(candidate)
		}
		if key == "" {
			return false, fs.ErrNotExist
		}
		kind, ok := decisionKindForLabel(state.Records[string(key)].Question, label)
		if !ok {
			return false, ErrInvalidDecision
		}
		decision := Decision{Key: key, Kind: kind, At: at, Proof: OwnerProof{
			Channel: "buzz", QuestionID: questionID, QuestionDigest: digest, OptionLabel: label,
			AnswerMessageID: answerID, EventID: eventID,
		}}
		if kind == KindWrite {
			decision.AutoAllowRule = state.Records[string(key)].Question.AutoAllowRule
		}
		if err := validateDecision(decision); err != nil {
			return false, err
		}
		return applyDecision(state, key, decision)
	})
	if err == nil {
		LogEvictions(evicted)
	}
	return err
}
