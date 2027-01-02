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
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const (
	OwnerActionPending = "pending"
	OwnerActionDone    = "done"
	OwnerActionRefused = "refused"
	OwnerSendSent      = "sent"

	ownerActionRecordVersion = 1
	ownerActionRecordLimit   = 16 << 10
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
	TeamRequest *TeamRequest      `json:"team_request,omitempty"`
}

// TeamRequester is the agent that asked the owner to approve a new team. Root
// is private server-side routing state; it never belongs in a page snapshot.
type TeamRequester struct {
	Handle  string `json:"handle"`
	Session string `json:"session,omitempty"`
	Root    string `json:"root"`
	RootID  string `json:"root_id"`
}

// TeamRequestSeat is the public launch subject for one requested seat. Argv
// is the complete command line, including any bypass arguments.
type TeamRequestSeat struct {
	Handle     string   `json:"handle"`
	Argv       []string `json:"argv,omitempty"`
	BypassArgs []string `json:"bypass_args,omitempty"`
}

// TeamRequestTrust is saved with a request so the owner can see the exact
// launch subject before approval. The token is private server-side evidence;
// the folder and seat commands are safe to project onto the request card.
type TeamRequestTrust struct {
	TrustToken       string            `json:"trust_token,omitempty"`
	TrustRequired    bool              `json:"trust_required,omitempty"`
	TrustProjectRoot string            `json:"trust_project_root,omitempty"`
	TrustSeats       []TeamRequestSeat `json:"trust_seats,omitempty"`
}

// TeamRequest binds a saved team-create action to its requester and original
// public request. Payload holds the private launch plan; PlanDigest is the
// exact plan the owner approves. ExpiresAt is never renewed by a repeat.
type TeamRequest struct {
	Requester           TeamRequester     `json:"requester"`
	Request             TeamCreateRequest `json:"request"`
	PlanDigest          string            `json:"plan_digest"`
	ExpiresAt           time.Time         `json:"expires_at"`
	NoticeID            string            `json:"notice_id,omitempty"`
	NoticeThread        string            `json:"notice_thread,omitempty"`
	StartupNoticeID     string            `json:"startup_notice_id,omitempty"`
	StartupNoticeThread string            `json:"startup_notice_thread,omitempty"`
	TeamRequestTrust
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

func instructionFingerprint(q AnswerRequest) string {
	raw, _ := json.Marshal(struct {
		Version                       int
		Action, Session, Item, Handle string
		Text, Reason, Disposition, PR string
		Expect                        string `json:",omitempty"` // Preserve fingerprints for actions saved before generation checks.
	}{ownerActionRecordVersion, q.Action, q.Session, q.Item, q.Handle, q.Text, q.Reason, q.Disposition, q.PR, q.Expect})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// overruleFingerprint names one overrule: the decision record and the option
// asked for. A retry of the same click has the same fingerprint.
func overruleFingerprint(q AnswerRequest) string {
	raw, _ := json.Marshal(struct {
		Version              int
		Action, Item, Option string
	}{ownerActionRecordVersion, q.Action, q.Item, q.Option})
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
	case ActionOwnerFollowEnd:
		return ownerFollowEndFingerprint(q), nil
	case ActionTeamCreate:
		return teamCreateFingerprint(q)
	case ActionCloseSession, ActionResumeSession:
		return ownerLaunchFingerprint(q), nil
	case ActionInstructionAccept, ActionInstructionDone, ActionInstructionDrop, ActionInstructionAgain:
		return instructionFingerprint(q), nil
	case "overrule":
		return overruleFingerprint(q), nil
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
	if state == OwnerSendSent && q.Action != ActionSendHandle && q.Action != ActionOwnerFollowEnd && q.Action != ActionChangeModel && q.Action != ActionRemoveCoder {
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

// RequestTeamCreate saves an agent's exact plan without starting creation.
// The same requester and request fingerprint reuse an unexpired open request.
// The saved action remains the creation journal used after owner approval.
func (s Store) RequestTeamCreate(q AnswerRequest, requester TeamRequester, planDigest string, expiresAt time.Time, payload json.RawMessage, now time.Time, trust ...TeamRequestTrust) (record OwnerActionRecord, created bool, err error) {
	err = lock.WithExclusiveFileLock(filepath.Join(s.Dir, "owner-actions.lock"), func() error {
		record, created, err = s.requestTeamCreate(q, requester, planDigest, expiresAt, payload, now, trust...)
		return err
	})
	return record, created, err
}

func (s Store) requestTeamCreate(q AnswerRequest, requester TeamRequester, planDigest string, expiresAt time.Time, payload json.RawMessage, now time.Time, trust ...TeamRequestTrust) (OwnerActionRecord, bool, error) {
	if q.Action != ActionTeamCreate || !validOwnerActionID(q.ActionID) || !validSHA256Digest(planDigest) || !expiresAt.After(now) || !json.Valid(payload) {
		return OwnerActionRecord{}, false, errors.New("invalid team create request")
	}
	if requester.Handle == "" || requester.Root == "" || requester.RootID == "" {
		return OwnerActionRecord{}, false, errors.New("invalid team requester")
	}
	fingerprint, err := teamCreateFingerprint(q)
	if err != nil {
		return OwnerActionRecord{}, false, err
	}
	dir := filepath.Join(s.Dir, "owner-actions")
	entries, readErr := os.ReadDir(dir)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return OwnerActionRecord{}, false, readErr
	}
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if entry.IsDir() || !ok || !validOwnerActionID(id) {
			continue
		}
		record, found, err := s.readOwnerAction(id)
		if err != nil {
			return OwnerActionRecord{}, false, err
		}
		if !found || record.TeamRequest == nil || record.Terminal || record.State != OwnerActionPending || record.Fingerprint != fingerprint || record.TeamRequest.Requester != requester {
			continue
		}
		if record.TeamRequest.PlanDigest == "" || record.TeamRequest.ExpiresAt.IsZero() {
			return OwnerActionRecord{}, false, errors.New("team create request has invalid metadata")
		}
		if record.TeamRequest.ExpiresAt.After(now) {
			return record, false, nil
		}
	}
	if record, found, err := s.LookupOwnerAction(q); err != nil || found {
		return record, false, err
	}
	var request TeamCreateRequest
	if err := json.Unmarshal([]byte(q.Payload), &request); err != nil {
		return OwnerActionRecord{}, false, errors.New("invalid team create request payload")
	}
	requestTrust := TeamRequestTrust{}
	if len(trust) > 0 {
		requestTrust = trust[0]
	}
	record := OwnerActionRecord{Version: ownerActionRecordVersion, ActionID: q.ActionID, Fingerprint: fingerprint, State: OwnerActionPending,
		Payload: payload, TeamRequest: &TeamRequest{Requester: requester, Request: request, PlanDigest: planDigest, ExpiresAt: expiresAt.UTC(), TeamRequestTrust: requestTrust}}
	if err := s.writeOwnerAction(record); err != nil {
		return OwnerActionRecord{}, false, fmt.Errorf("save team create request: %w", err)
	}
	return record, true, nil
}

const TeamRequestWithdrawn = "withdrawn"

// WithdrawTeamRequest lets only its original requester end an open request.
// Repeating a completed withdrawal is idempotent; every other terminal state
// belongs to the owner or the creation flow and cannot be rewritten here.
func (s Store) WithdrawTeamRequest(actionID string, requester TeamRequester, now time.Time) (record OwnerActionRecord, changed bool, err error) {
	// Approval holds this lock across its state check and the creation flow.
	// Recheck the journal under the same lock so withdrawal cannot overtake it.
	err = lock.WithExclusiveFileLock(filepath.Join(s.Dir, "owner-answer.lock"), func() error {
		record, changed, err = s.withdrawTeamRequest(actionID, requester, now)
		return err
	})
	return record, changed, err
}

func (s Store) withdrawTeamRequest(actionID string, requester TeamRequester, now time.Time) (OwnerActionRecord, bool, error) {
	record, found, err := s.ReadOwnerAction(actionID)
	if err != nil || !found {
		return OwnerActionRecord{}, false, errors.New("team request is unavailable")
	}
	if record.TeamRequest == nil || record.TeamRequest.Requester != requester {
		return OwnerActionRecord{}, false, errors.New("team request belongs to another requester or is not a team request")
	}
	if record.Terminal && record.State == TeamRequestWithdrawn {
		return record, false, nil
	}
	if record.Terminal || record.State != OwnerActionPending {
		return OwnerActionRecord{}, false, errors.New("team request has already ended or creation has started")
	}
	if !record.TeamRequest.ExpiresAt.After(now) {
		return OwnerActionRecord{}, false, errors.New("team request has expired")
	}
	payload, err := json.Marshal(record.TeamRequest.Request)
	if err != nil {
		return OwnerActionRecord{}, false, err
	}
	q := AnswerRequest{Action: ActionTeamCreate, ActionID: actionID, Payload: string(payload)}
	result := AnswerResult{ActionID: actionID, Outcome: TeamRequestWithdrawn, OK: true}
	if err := s.CommitOwnerAction(q, OwnerActionPending, TeamRequestWithdrawn, result, record.Payload, true); err != nil {
		return OwnerActionRecord{}, false, err
	}
	record, _, err = s.ReadOwnerAction(actionID)
	return record, true, err
}

// RecordTeamRequestNotice preserves the confirmed requester result on the
// terminal action. A recorded notice makes terminal replays read-only.
func (s Store) RecordTeamRequestNotice(actionID, id, thread string) error {
	return s.recordTeamRequestNotice(actionID, id, thread, false)
}

// RecordTeamRequestStartupNotice preserves the one trust-wait notice without
// consuming the final result notice slot.
func (s Store) RecordTeamRequestStartupNotice(actionID, id, thread string) error {
	return s.recordTeamRequestNotice(actionID, id, thread, true)
}

func (s Store) recordTeamRequestNotice(actionID, id, thread string, startup bool) error {
	if id == "" || thread == "" {
		return errors.New("team request notice is incomplete")
	}
	record, found, err := s.ReadOwnerAction(actionID)
	if err != nil || !found || record.TeamRequest == nil || !startup && !record.Terminal || startup && (record.Terminal || record.State != TeamRequestStarting) {
		return errors.New("team request result is unavailable")
	}
	request := *record.TeamRequest
	if startup {
		if request.StartupNoticeID == id && request.StartupNoticeThread == thread {
			return nil
		}
		if request.StartupNoticeID != "" || request.StartupNoticeThread != "" {
			return errors.New("team request already has another startup notice")
		}
		request.StartupNoticeID, request.StartupNoticeThread = id, thread
	} else {
		if request.NoticeID == id && request.NoticeThread == thread {
			return nil
		}
		if request.NoticeID != "" || request.NoticeThread != "" {
			return errors.New("team request already has another notice")
		}
		request.NoticeID, request.NoticeThread = id, thread
	}
	record.TeamRequest = &request
	return s.writeOwnerAction(record)
}

// CommitOwnerAction moves an unchanged reservation to its next state. The
// caller validates the action-specific result and payload before this write.
func (s Store) CommitOwnerAction(q AnswerRequest, from, to string, result AnswerResult, payload json.RawMessage, terminal bool) error {
	if strings.TrimSpace(from) == "" || strings.TrimSpace(to) == "" || len(payload) > 0 && !json.Valid(payload) {
		return errors.New("owner action transition or payload is invalid")
	}
	if to == OwnerSendSent && q.Action != ActionSendHandle && q.Action != ActionOwnerFollowEnd && q.Action != ActionChangeModel && q.Action != ActionRemoveCoder {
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
