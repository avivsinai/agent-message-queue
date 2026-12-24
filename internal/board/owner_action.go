package board

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	OwnerActionPending = "pending"
	OwnerActionDone    = "done"
	OwnerActionRefused = "refused"
	OwnerSendSent      = "sent"

	ownerActionRecordVersion = 1
	ownerActionRecordLimit   = 16 << 10
	dispatchReasonMaxBytes   = 1024
)

var ErrOwnerActionConflict = errors.New("owner action id already names another request")

// OwnerActionRecord is the board-owned action journal. Payload is an optional
// action-owned JSON value. Each action strict-decodes and validates its schema.
type OwnerActionRecord struct {
	Version     int               `json:"version"`
	ActionID    string            `json:"action_id"`
	Fingerprint string            `json:"fingerprint"`
	State       string            `json:"state"`
	Result      AnswerResult      `json:"result"`
	ModelChange *OwnerModelChange `json:"model_change,omitempty"`
	Payload     json.RawMessage   `json:"payload,omitempty"`
	Terminal    bool              `json:"terminal,omitempty"`
}

// IsDispatchAction reports whether action is an allowlisted board dispatch mutation.
func IsDispatchAction(action string) bool {
	return action == ActionDispatchAssign || action == ActionDispatchReopen || action == ActionDispatchMove || action == ActionDispatchFinish
}

// DispatchThreadID returns the deterministic AMQ thread ID that `amq dispatch`
// uses for work item ref.
func DispatchThreadID(item string) string {
	return format.DispatchThreadID(item)
}

func validOwnerSendShape(q AnswerRequest) bool {
	return q.Action == ActionSendHandle && q.Item == "" && q.Option == "" && q.Payload == "" && validOwnerActionID(q.ActionID) &&
		(q.Kind == "todo" || q.Kind == "question") && validHandle(q.Handle) &&
		(q.Session == "" || validHandle(q.Session)) && strings.TrimSpace(q.Text) != "" &&
		q.Generation == "" && q.Model == "" && q.CurrentModel == "" &&
		q.Reason == "" && q.Disposition == "" && q.PR == "" && q.Expect == ""
}

func ValidateOwnerSend(q AnswerRequest) bool {
	if !validOwnerSendShape(q) || len(q.Text) > answerTextMaxBytes {
		return false
	}
	if len(q.Context) == 0 {
		return true
	}
	if q.Kind != "todo" || len(q.Context) > ownerActionRecordLimit {
		return false
	}
	var context map[string]any
	if err := json.Unmarshal(q.Context, &context); err != nil || context == nil || len(q.Labels) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, label := range q.Labels {
		if label == "" || len(label) > 64 || seen[label] || strings.ContainsAny(label, " \t\r\n,=") {
			return false
		}
		seen[label] = true
	}
	return true
}

func validDispatchItem(item string) bool {
	if item == "" || strings.HasPrefix(item, "-") {
		return false
	}
	_, ok, err := format.ParseTaskRef(map[string]any{format.TaskRefKey: item})
	return err == nil && ok
}

func validDispatchReason(reason string) bool {
	trimmed := strings.TrimSpace(reason)
	if trimmed == "" || len(trimmed) > dispatchReasonMaxBytes {
		return false
	}
	return !strings.ContainsFunc(reason, format.IsControl)
}

func validDispatchPR(pr string) bool {
	if pr == "" || len(pr) > 9 || pr[0] == '0' {
		return false
	}
	for i := 0; i < len(pr); i++ {
		if pr[i] < '0' || pr[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(pr)
	return err == nil && n > 0
}

func validDispatchShape(q AnswerRequest) bool {
	if !validOwnerActionID(q.ActionID) || !validDispatchItem(q.Item) || q.Option != "" || q.Kind != "" || q.Generation != "" ||
		q.Model != "" || q.CurrentModel != "" ||
		(q.Session != "" && !validHandle(q.Session)) || (q.Expect != "" && !validMessageID(q.Expect)) {
		return false
	}
	switch q.Action {
	case ActionDispatchAssign, ActionDispatchReopen:
		return validHandle(q.Handle) && q.Reason == "" && q.Disposition == "" && q.PR == "" && q.Expect == ""
	case ActionDispatchMove:
		return validHandle(q.Handle) && q.Text == "" && validDispatchReason(q.Reason) && q.Disposition == "" && q.PR == ""
	case ActionDispatchFinish:
		if q.Handle != "" || q.Text != "" {
			return false
		}
		if q.Disposition != "" {
			switch q.Disposition {
			case "done", "wontfix", "withdrawn":
			default:
				return false
			}
			return q.PR == "" && validDispatchReason(q.Reason)
		}
		if q.Reason != "" {
			return false
		}
		return q.PR == "" || validDispatchPR(q.PR)
	default:
		return false
	}
}

func ValidateDispatchRequest(q AnswerRequest) bool {
	return validDispatchShape(q) && len(q.Text) <= answerTextMaxBytes
}

// ValidateInstructionAccept admits only exact instruction and deviation IDs.
// Client text, routes, context and provider arguments have no authority.
func ValidateInstructionAccept(q AnswerRequest) bool {
	return q.Action == ActionInstructionAccept && validOwnerActionID(q.ActionID) && validMessageID(q.Item) && validMessageID(q.Expect) &&
		q.Option == "" && q.Text == "" && q.Session == "" && q.Handle == "" && q.Kind == "" && q.Generation == "" &&
		q.Model == "" && q.CurrentModel == "" && q.Reason == "" && q.Disposition == "" && q.PR == "" && q.Payload == "" &&
		len(q.Context) == 0 && len(q.Labels) == 0
}

// OwnerActionExpired matches completed-record retention. Saved-result
// lookup runs first, so retained records still replay at the minute boundary.
func OwnerActionExpired(id string, now time.Time) bool {
	created, ok := ownerActionTime(id)
	return !ok || created.Add(prunedIDHorizon).Before(now)
}

// OwnerActionInFuture identifies an id minted after the board's clock.
func OwnerActionInFuture(id string, now time.Time) bool {
	created, ok := ownerActionTime(id)
	return !ok || created.After(now)
}

func ownerActionTime(id string) (time.Time, bool) {
	if !validOwnerActionID(id) {
		return time.Time{}, false
	}
	minutes, err := strconv.ParseUint(id[2:10], 16, 32)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(int64(minutes)*60, 0), true
}

func ownerSendFingerprint(q AnswerRequest) string {
	raw, _ := json.Marshal(struct {
		Version                 int
		Action, Session, Handle string
		Kind, Text              string
		Context                 json.RawMessage `json:",omitempty"`
		Labels                  []string        `json:",omitempty"`
	}{ownerActionRecordVersion, q.Action, q.Session, q.Handle, q.Kind, q.Text, q.Context, q.Labels})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func dispatchFingerprint(q AnswerRequest) string {
	raw, _ := json.Marshal(struct {
		Version                       int
		Action, Session, Item, Handle string
		Text, Reason, Disposition, PR string
		Expect                        string `json:",omitempty"` // Preserve fingerprints for actions saved before generation checks.
	}{ownerActionRecordVersion, q.Action, q.Session, q.Item, q.Handle, q.Text, q.Reason, q.Disposition, q.PR, q.Expect})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func ownerActionPath(dir, actionID string) string {
	return filepath.Join(dir, "owner-actions", actionID+".json")
}

func ownerActionFingerprint(q AnswerRequest) (string, error) {
	switch q.Action {
	case ActionChangeModel, ActionChangeModelExecute:
		return modelChangeFingerprint(q), nil
	case ActionRemoveCoder:
		return coderRemovalFingerprint(q), nil
	case ActionSendHandle:
		return ownerSendFingerprint(q), nil
	case ActionTeamCreate:
		return teamCreateFingerprint(q)
	case ActionCloseSession, ActionResumeSession:
		return ownerLaunchFingerprint(q), nil
	case ActionDispatchAssign, ActionDispatchReopen, ActionDispatchMove, ActionDispatchFinish,
		ActionInstructionAccept, ActionInstructionDone, ActionInstructionDrop, ActionInstructionAgain:
		return dispatchFingerprint(q), nil
	default:
		return "", fmt.Errorf("owner action %q has no fingerprint schema", q.Action)
	}
}

// ReadOwnerAction reads one owner action by id for an owner-terminal resume.
// Callers still authenticate the request fingerprint before any mutation.
func (s Store) ReadOwnerAction(actionID string) (OwnerActionRecord, bool, error) {
	if !validOwnerActionID(actionID) {
		return OwnerActionRecord{}, false, errors.New("invalid owner action id")
	}
	return s.readOwnerAction(actionID)
}

// LookupOwnerAction examines the durable journal without reserving a new
// action. The dispatch path calls it before every transient source guard.
func (s Store) LookupOwnerAction(q AnswerRequest) (OwnerActionRecord, bool, error) {
	if q.Action == ActionChangeModel {
		return s.lookupOwnerModelChange(q)
	}
	if q.Action == ActionRemoveCoder {
		return s.lookupOwnerCoderRemoval(q)
	}
	fingerprint, err := ownerActionFingerprint(q)
	if err != nil {
		return OwnerActionRecord{}, false, err
	}
	record, found, err := s.readOwnerAction(q.ActionID)
	if err != nil || !found {
		return OwnerActionRecord{}, found, err
	}
	if record.ActionID != q.ActionID || record.Fingerprint != fingerprint || record.Version != ownerActionRecordVersion {
		return OwnerActionRecord{}, true, ErrOwnerActionConflict
	}
	if strings.TrimSpace(record.State) == "" || len(record.Payload) > 0 && !json.Valid(record.Payload) {
		return OwnerActionRecord{}, true, errors.New("owner action has an invalid state or payload")
	}
	return record, true, nil
}

// ReserveOwnerAction writes the initial state before dispatch. A found record
// belongs to the action, which validates whether it replays, advances, or stays
// indeterminate. No found record is overwritten here.
func (s Store) ReserveOwnerAction(q AnswerRequest, state string) (OwnerActionRecord, bool, error) {
	if strings.TrimSpace(state) == "" {
		return OwnerActionRecord{}, false, errors.New("owner action initial state is blank")
	}
	if state == OwnerSendSent && q.Action != ActionSendHandle && q.Action != ActionChangeModel && q.Action != ActionRemoveCoder {
		return OwnerActionRecord{}, false, errors.New("owner action state sent is reserved for send.handle")
	}
	record, found, err := s.LookupOwnerAction(q)
	if err != nil || found {
		return record, found, err
	}
	fingerprint, _ := ownerActionFingerprint(q)
	record = OwnerActionRecord{Version: ownerActionRecordVersion, ActionID: q.ActionID, Fingerprint: fingerprint, State: state}
	if q.Action == ActionChangeModelExecute {
		record.Payload = OwnerModelReplacementPayload(q, "")
	}
	if err := s.writeOwnerAction(record); err != nil {
		return OwnerActionRecord{}, false, fmt.Errorf("reserve owner action: %w", err)
	}
	return record, false, nil
}

// CommitOwnerAction moves an unchanged reservation to its next state. The
// caller validates the action-specific result and payload before this write.
func (s Store) CommitOwnerAction(q AnswerRequest, from, to string, result AnswerResult, payload json.RawMessage, terminal bool) error {
	if strings.TrimSpace(from) == "" || strings.TrimSpace(to) == "" || len(payload) > 0 && !json.Valid(payload) {
		return errors.New("owner action transition or payload is invalid")
	}
	if to == OwnerSendSent && q.Action != ActionSendHandle && q.Action != ActionChangeModel && q.Action != ActionRemoveCoder {
		return errors.New("owner action state sent is reserved for send.handle")
	}
	record, found, err := s.readOwnerAction(q.ActionID)
	if err != nil {
		return err
	}
	fingerprint, _ := ownerActionFingerprint(q)
	if !found || record.Version != ownerActionRecordVersion || record.Fingerprint != fingerprint || record.State != from {
		return errors.New("owner action reservation changed before completion")
	}
	if record.Terminal || record.State == OwnerSendSent {
		return errors.New("owner action is already terminal")
	}
	if q.Action == ActionRemoveCoder && len(payload) == 0 {
		payload = record.Payload
	}
	record.State, record.Result, record.Payload, record.Terminal = to, result, payload, terminal
	if err := s.writeOwnerAction(record); err != nil {
		return fmt.Errorf("commit owner action: %w", err)
	}
	return nil
}

// pruneOwnerActions removes old completed attempts with the same retention
// age as message history. Pending, corrupt and uncertain records stay: they
// are the only evidence that an automatic retry is unsafe.
func (s Store) pruneOwnerActions(now time.Time) {
	dir := filepath.Join(s.Dir, "owner-actions")
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if entry.IsDir() || !ok || !validOwnerActionID(id) {
			continue
		}
		record, found, err := s.readOwnerAction(id)
		if err != nil || !found || !record.Terminal && record.State != OwnerSendSent {
			continue
		}
		path := ownerActionPath(s.Dir, id)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.ModTime().Add(prunedIDHorizon).Before(now) {
			_ = os.Remove(path)
		}
	}
}

func (s Store) readOwnerAction(actionID string) (OwnerActionRecord, bool, error) {
	var record OwnerActionRecord
	if !validOwnerActionID(actionID) {
		return record, false, errors.New("invalid owner action id")
	}
	raw, err := fsq.ReadRegularNoFollowBounded(ownerActionPath(s.Dir, actionID), ownerActionRecordLimit)
	if errors.Is(err, os.ErrNotExist) {
		return record, false, nil
	}
	if err != nil {
		return record, false, fmt.Errorf("read owner action reservation: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&record); err != nil {
		return record, false, fmt.Errorf("read owner action reservation: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return record, false, errors.New("read owner action reservation: trailing data")
	}
	if _, err := hex.DecodeString(record.Fingerprint); err != nil || len(record.Fingerprint) != sha256.Size*2 {
		return record, false, errors.New("read owner action reservation: invalid fingerprint")
	}
	return record, true, nil
}

func (s Store) writeOwnerAction(record OwnerActionRecord) error {
	raw, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	if len(raw)+1 > ownerActionRecordLimit {
		return errors.New("owner action record exceeds its size limit")
	}
	_, err = s.writeFile(filepath.Join("owner-actions", record.ActionID+".json"), append(raw, '\n'), 0o600)
	return err
}
