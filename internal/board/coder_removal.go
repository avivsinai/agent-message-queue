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
	"strings"
	"time"
)

// CoderRemovalEvidence binds a lead question to the checked team and action.
type CoderRemovalEvidence struct {
	ActionID string `json:"action_id"`
	Session  string `json:"session"`
	Handle   string `json:"handle"`
	Lead     string `json:"lead"`
}

func validCoderRemovalShape(q AnswerRequest) bool {
	return q.Action == ActionRemoveCoder && validOwnerActionID(q.ActionID) &&
		q.Item == "" && q.Option == "" && q.Text == "" && q.Kind == "question" &&
		validHandle(q.Handle) && q.Handle != reservedHuman &&
		validHandle(q.Session) && q.Generation == "" &&
		q.Model == "" && q.CurrentModel == "" &&
		q.Reason == "" && q.Disposition == "" && q.PR == "" && q.Expect == "" &&
		len(q.Context) == 0 && len(q.Labels) == 0
}

// removableTeamRole is the single role gate shared by the row and the owner
// action. Only coders qualify now; another role needs an explicit slice.
func removableTeamRole(role string) bool {
	return role == "coder"
}

// CanRemoveCoder applies the same role gate at the command boundary.
func CanRemoveCoder(role string) bool { return removableTeamRole(role) }

func teamCanRemoveCoder(page TeamSessionPage, agent teamAgentFace) bool {
	if page.Session == "" || page.RecordReadError || agent.Handle == reservedHuman || !removableTeamRole(agent.Role) {
		return false
	}
	return page.OwnerSendHandle != "" && page.OwnerSendHandle != agent.Handle
}

// ValidateCoderRemoval accepts only the fixed question form. The server
// resolves the lead and all message content; the client supplies no prose.
func ValidateCoderRemoval(q AnswerRequest) bool {
	return validCoderRemovalShape(q) && len(q.Text) <= answerTextMaxBytes
}

func coderRemovalFingerprint(q AnswerRequest) string {
	raw, _ := json.Marshal(struct {
		Version                 int
		Action, Session, Handle string
		Kind, Text              string
	}{ownerActionRecordVersion, q.Action, q.Session, q.Handle, q.Kind, q.Text})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func validCoderRemovalScope(scope OwnerModelChange) bool {
	_, identityErr := time.Parse(time.RFC3339Nano, scope.IdentityObservedAt)
	_, recordErr := time.Parse(time.RFC3339, scope.RecordCreatedUTC)
	return identityErr == nil && recordErr == nil && scope.Model == "" && scope.CurrentModel == "" &&
		validHandle(scope.Lead) && scope.Lead != reservedHuman && scope.Lead != scope.Handle &&
		validCoderRemovalShape(AnswerRequest{Action: ActionRemoveCoder, ActionID: "A-00000000-000000000000",
			Session: scope.Session, Handle: scope.Handle, Kind: "question"})
}

// CoderRemovalScope decodes the checked team scope. The common scope type is
// shared with model changes; model fields are forbidden for a removal.
func CoderRemovalScope(payload json.RawMessage) (OwnerModelChange, bool) {
	var scope OwnerModelChange
	if len(payload) == 0 || len(payload) > ownerActionRecordLimit {
		return scope, false
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&scope); err != nil {
		return scope, false
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return scope, false
	}
	return scope, validCoderRemovalScope(scope)
}

func validCoderRemovalSentResult(record OwnerActionRecord, scope OwnerModelChange) bool {
	return !record.Terminal && record.Result.ActionID == record.ActionID && record.Result.ID != "" &&
		record.Result.Recipient == scope.Lead && record.Result.Thread == ownerRecipientThread(scope.Lead) &&
		!record.Result.Indeterminate
}

func (s Store) lookupOwnerCoderRemoval(q AnswerRequest) (OwnerActionRecord, bool, error) {
	record, found, err := s.readOwnerAction(q.ActionID)
	if err != nil || !found {
		return OwnerActionRecord{}, found, err
	}
	scope, valid := CoderRemovalScope(record.Payload)
	if record.ActionID != q.ActionID || record.Fingerprint != coderRemovalFingerprint(q) ||
		record.Version != ownerActionRecordVersion || record.ModelChange != nil {
		return OwnerActionRecord{}, true, ErrOwnerActionConflict
	}
	if !valid || scope.Session != q.Session || scope.Handle != q.Handle || record.Terminal {
		return OwnerActionRecord{}, true, ErrOwnerSendIndeterminate
	}
	if record.State != OwnerActionPending && record.State != OwnerSendSent {
		return OwnerActionRecord{}, true, ErrOwnerSendIndeterminate
	}
	if record.Result.Thread != "" && record.Result.Thread != ownerRecipientThread(scope.Lead) {
		return OwnerActionRecord{}, true, ErrOwnerSendIndeterminate
	}
	if record.State == OwnerSendSent && !validCoderRemovalSentResult(record, scope) {
		return OwnerActionRecord{}, true, ErrOwnerSendIndeterminate
	}
	return record, true, nil
}

// FindOwnerCoderRemoval returns the one live request for this exact coder
// generation. The caller holds the answer lock across lookup and reservation.
func (s Store) FindOwnerCoderRemoval(scope OwnerModelChange) (OwnerActionRecord, bool, error) {
	if !validCoderRemovalScope(scope) {
		return OwnerActionRecord{}, false, errors.New("invalid owner coder-removal scope")
	}
	entries, err := os.ReadDir(filepath.Join(s.Dir, "owner-actions"))
	if errors.Is(err, os.ErrNotExist) {
		return OwnerActionRecord{}, false, nil
	}
	if err != nil {
		return OwnerActionRecord{}, false, fmt.Errorf("read owner action reservations: %w", err)
	}
	var match *OwnerActionRecord
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if entry.IsDir() || !ok || !validOwnerActionID(id) {
			continue
		}
		record, found, err := s.readOwnerAction(id)
		if err != nil {
			return OwnerActionRecord{}, false, err
		}
		if !found || record.ModelChange != nil || len(record.Payload) == 0 {
			continue
		}
		if record.ActionID != id || record.Version != ownerActionRecordVersion {
			return OwnerActionRecord{}, false, errors.New("owner coder-removal reservation is invalid")
		}
		if isTeamCreateProgress(record) {
			continue
		}
		savedScope, valid := CoderRemovalScope(record.Payload)
		if !valid {
			return OwnerActionRecord{}, false, errors.New("owner coder-removal reservation is invalid")
		}
		if savedScope.Session != scope.Session || savedScope.Handle != scope.Handle ||
			savedScope.IdentityObservedAt != scope.IdentityObservedAt || savedScope.RecordCreatedUTC != scope.RecordCreatedUTC {
			continue
		}
		if savedScope.Lead != scope.Lead {
			return OwnerActionRecord{}, false, errors.New("owner coder-removal reservation lead changed")
		}
		request := AnswerRequest{Action: ActionRemoveCoder, ActionID: id, Session: scope.Session, Handle: scope.Handle, Kind: "question"}
		if record.Fingerprint != coderRemovalFingerprint(request) {
			return OwnerActionRecord{}, false, errors.New("owner coder-removal reservation fingerprint changed")
		}
		if record.State != OwnerActionPending && record.State != OwnerSendSent {
			if record.Terminal {
				continue
			}
			return OwnerActionRecord{}, false, errors.New("owner coder-removal reservation state is invalid")
		}
		if record.State == OwnerSendSent && !validCoderRemovalSentResult(record, savedScope) {
			return OwnerActionRecord{}, false, errors.New("owner coder-removal sent result is invalid")
		}
		if match != nil {
			return OwnerActionRecord{}, false, errors.New("multiple owner coder-removal reservations name the same coder")
		}
		saved := record
		match = &saved
	}
	if match == nil {
		return OwnerActionRecord{}, false, nil
	}
	return *match, true, nil
}

// ReserveOwnerCoderRemoval stores the server-resolved lead and generation.
func (s Store) ReserveOwnerCoderRemoval(q AnswerRequest, scope OwnerModelChange) (OwnerActionRecord, bool, error) {
	if q.Action != ActionRemoveCoder || scope.Session != q.Session || scope.Handle != q.Handle || !validCoderRemovalScope(scope) {
		return OwnerActionRecord{}, false, ErrOwnerActionConflict
	}
	record, found, err := s.lookupOwnerCoderRemoval(q)
	if err != nil {
		return OwnerActionRecord{}, false, err
	}
	if found && record.State == OwnerSendSent {
		record.Result.Replayed = true
		return record, true, nil
	}
	if found {
		return OwnerActionRecord{}, false, ErrOwnerSendIndeterminate
	}
	payload, _ := json.Marshal(scope)
	record = OwnerActionRecord{Version: ownerActionRecordVersion, ActionID: q.ActionID,
		Fingerprint: coderRemovalFingerprint(q), State: OwnerActionPending, Payload: payload}
	if err := s.writeOwnerAction(record); err != nil {
		return OwnerActionRecord{}, false, fmt.Errorf("reserve owner action: %w", err)
	}
	return record, false, nil
}

// ResumeOwnerCoderRemoval admits only the matching pending scope after a
// committed question has been found. It never authorizes a replacement send.
func (s Store) ResumeOwnerCoderRemoval(q AnswerRequest, lead string) (OwnerActionRecord, bool, error) {
	if q.Action != ActionRemoveCoder {
		return OwnerActionRecord{}, false, ErrOwnerActionConflict
	}
	record, found, err := s.lookupOwnerCoderRemoval(q)
	scope, valid := CoderRemovalScope(record.Payload)
	if err != nil || !found || record.State != OwnerActionPending || !valid || scope.Lead != lead {
		return OwnerActionRecord{}, false, ErrOwnerSendIndeterminate
	}
	return record, false, nil
}
