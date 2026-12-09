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

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	OwnerSendPending = "pending"
	OwnerSendSent    = "sent"

	ownerSendRecordVersion = 1
	ownerSendRecordLimit   = 16 << 10
)

var (
	ErrOwnerSendConflict      = errors.New("owner action id already names another request")
	ErrOwnerSendIndeterminate = errors.New("owner action is reserved or its delivery is indeterminate")
)

// OwnerSendRecord is the board-owned delivery journal. The request fingerprint,
// not the text, persists so a retry cannot borrow an id for another message.
type OwnerSendRecord struct {
	Version     int          `json:"version"`
	ActionID    string       `json:"action_id"`
	Fingerprint string       `json:"fingerprint"`
	State       string       `json:"state"`
	Result      AnswerResult `json:"result"`
}

func validOwnerSendShape(q AnswerRequest) bool {
	return q.Action == ActionSendHandle && q.Item == "" && q.Option == "" && validOwnerActionID(q.ActionID) &&
		(q.Kind == "todo" || q.Kind == "question") && validHandle(q.Handle) &&
		(q.Session == "" || validHandle(q.Session)) && strings.TrimSpace(q.Text) != ""
}

func ValidateOwnerSend(q AnswerRequest) bool {
	return validOwnerSendShape(q) && len(q.Text) <= answerTextMaxBytes
}

// OwnerSendActionExpired matches completed-record retention. Saved-result
// lookup runs first, so retained records still replay at the minute boundary.
func OwnerSendActionExpired(id string, now time.Time) bool {
	created, ok := ownerSendActionTime(id)
	return !ok || created.Add(prunedIDHorizon).Before(now)
}

// OwnerSendActionInFuture identifies an id minted after the board's clock.
func OwnerSendActionInFuture(id string, now time.Time) bool {
	created, ok := ownerSendActionTime(id)
	return !ok || created.After(now)
}

func ownerSendActionTime(id string) (time.Time, bool) {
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
	}{ownerSendRecordVersion, q.Action, q.Session, q.Handle, q.Kind, q.Text})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func ownerSendPath(dir, actionID string) string {
	return filepath.Join(dir, "owner-actions", actionID+".json")
}

// LookupOwnerSend examines the durable journal without reserving a new
// action. The dispatch path calls it before every transient source guard.
func (s Store) LookupOwnerSend(q AnswerRequest) (OwnerSendRecord, bool, error) {
	fingerprint := ownerSendFingerprint(q)
	record, found, err := s.readOwnerSend(q.ActionID)
	if err != nil || !found {
		return OwnerSendRecord{}, found, err
	}
	if record.ActionID != q.ActionID || record.Fingerprint != fingerprint || record.Version != ownerSendRecordVersion {
		return OwnerSendRecord{}, true, ErrOwnerSendConflict
	}
	if record.State != OwnerSendPending && record.State != OwnerSendSent {
		return OwnerSendRecord{}, true, ErrOwnerSendIndeterminate
	}
	if record.State == OwnerSendSent && (record.Result.ID == "" || record.Result.Recipient != q.Handle || record.Result.Thread == "") {
		return OwnerSendRecord{}, true, ErrOwnerSendIndeterminate
	}
	return record, true, nil
}

// ReserveOwnerSend either records a new pending action before dispatch, or
// returns a prior committed result. A prior pending/uncertain action fails
// closed: no later retry can turn an unknown delivery into a second send.
func (s Store) ReserveOwnerSend(q AnswerRequest) (OwnerSendRecord, bool, error) {
	fingerprint := ownerSendFingerprint(q)
	record, found, err := s.LookupOwnerSend(q)
	if err != nil {
		return OwnerSendRecord{}, false, err
	}
	if found && record.State == OwnerSendSent {
		record.Result.Replayed = true
		return record, true, nil
	}
	if found {
		return OwnerSendRecord{}, false, ErrOwnerSendIndeterminate
	}
	record = OwnerSendRecord{Version: ownerSendRecordVersion, ActionID: q.ActionID, Fingerprint: fingerprint, State: OwnerSendPending}
	if err := s.writeOwnerSend(record); err != nil {
		return OwnerSendRecord{}, false, fmt.Errorf("reserve owner action: %w", err)
	}
	return record, false, nil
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
		record, found, err := s.readOwnerSend(id)
		if err != nil || !found || record.State != OwnerSendSent {
			continue
		}
		path := ownerSendPath(s.Dir, id)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.ModTime().Add(prunedIDHorizon).Before(now) {
			_ = os.Remove(path)
		}
	}
}

// CompleteOwnerSend promotes only the identical pending reservation. If the
// durable update fails after delivery, the pending record still fails closed.
func (s Store) CompleteOwnerSend(q AnswerRequest, result AnswerResult) error {
	record, found, err := s.readOwnerSend(q.ActionID)
	if err != nil {
		return err
	}
	if !found || record.Version != ownerSendRecordVersion || record.Fingerprint != ownerSendFingerprint(q) || record.State != OwnerSendPending || result.ID == "" || result.Recipient != q.Handle || result.Thread == "" {
		return errors.New("owner action reservation changed before completion")
	}
	result.Replayed = false
	result.Indeterminate = false
	result.Reason = ""
	result.CheckThread = ""
	record.State = OwnerSendSent
	record.Result = result
	if err := s.writeOwnerSend(record); err != nil {
		return fmt.Errorf("commit owner action: %w", err)
	}
	return nil
}

func (s Store) readOwnerSend(actionID string) (OwnerSendRecord, bool, error) {
	var record OwnerSendRecord
	if !validOwnerActionID(actionID) {
		return record, false, errors.New("invalid owner action id")
	}
	raw, err := fsq.ReadRegularNoFollowBounded(ownerSendPath(s.Dir, actionID), ownerSendRecordLimit)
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

func (s Store) writeOwnerSend(record OwnerSendRecord) error {
	raw, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	_, err = s.writeFile(filepath.Join("owner-actions", record.ActionID+".json"), append(raw, '\n'), 0o600)
	return err
}
