package board

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

const (
	OwnerSendPending       = OwnerActionPending
	ownerSendRecordVersion = ownerActionRecordVersion
)

// OwnerSendRecord is the schema retained by existing model-request records.
type OwnerSendRecord = OwnerActionRecord

var (
	ErrOwnerSendConflict      = ErrOwnerActionConflict
	ErrOwnerSendIndeterminate = errors.New("owner action is reserved or its delivery is indeterminate")
)

// OwnerModelChange records the checked team lead and atomic model scope. The
// lead is required to recover the read-only thread after a failed response.
type OwnerModelChange struct {
	Session            string `json:"session,omitempty"`
	Handle             string `json:"handle"`
	Lead               string `json:"lead"`
	Model              string `json:"model"`
	CurrentModel       string `json:"current_model,omitempty"`
	IdentityObservedAt string `json:"identity_observed_at,omitempty"`
	RecordCreatedUTC   string `json:"record_created_utc,omitempty"`
}

const OwnerModelReplacementOperation = "seat_replace"

// OwnerModelReplacement identifies a direct model replacement in the generic
// owner-action payload. Released readers skip records without ModelChange.
type OwnerModelReplacement struct {
	Operation    string `json:"operation"`
	Session      string `json:"session"`
	Handle       string `json:"handle"`
	Model        string `json:"model"`
	CurrentModel string `json:"current_model,omitempty"`
	// TrustDigest is the declaration digest this action confirms.
	TrustDigest string `json:"trust_digest,omitempty"`
	// AskedTrustDigest is the digest a refusal asked the owner to confirm. The
	// text that explains it can hold prompts, so the journal never keeps it.
	AskedTrustDigest string `json:"asked_trust_digest,omitempty"`
}

// OwnerModelReplacementPayload is the journal payload of a replacement request.
func OwnerModelReplacementPayload(q AnswerRequest, askedTrustDigest string) json.RawMessage {
	payload, _ := json.Marshal(OwnerModelReplacement{Operation: OwnerModelReplacementOperation, Session: q.Session, Handle: q.Handle,
		Model: q.Model, CurrentModel: q.CurrentModel, TrustDigest: ConfirmedModelTrustDigest(q), AskedTrustDigest: askedTrustDigest})
	return payload
}

// ConfirmedModelTrustDigest returns the digest that a replacement request
// confirms, or "" for a request without a valid confirmation. The browser value
// is only a request: the launch command compares it with the declaration.
func ConfirmedModelTrustDigest(q AnswerRequest) string {
	var confirmation struct {
		Version     int    `json:"version"`
		TrustDigest string `json:"trust_digest"`
	}
	if q.Action != ActionChangeModelExecute || q.Payload == "" || len(q.Payload) > 256 || !uniqueJSONKeys([]byte(q.Payload)) {
		return ""
	}
	decoder := json.NewDecoder(strings.NewReader(q.Payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&confirmation); err != nil {
		return ""
	}
	if _, err := decoder.Token(); err != io.EOF || confirmation.Version != 1 || !validSHA256Digest(confirmation.TrustDigest) {
		return ""
	}
	return confirmation.TrustDigest
}

func DecodeOwnerModelReplacement(payload json.RawMessage) (OwnerModelReplacement, bool) {
	var replacement OwnerModelReplacement
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&replacement); err != nil {
		return OwnerModelReplacement{}, false
	}
	if decoder.More() || replacement.Operation != OwnerModelReplacementOperation || replacement.Handle == reservedHuman ||
		!validHandle(replacement.Session) || !validHandle(replacement.Handle) || !validModelAlias(replacement.Model) ||
		(replacement.CurrentModel != "" && !validModelAlias(replacement.CurrentModel)) ||
		(replacement.TrustDigest != "" && !validSHA256Digest(replacement.TrustDigest)) ||
		(replacement.AskedTrustDigest != "" && !validSHA256Digest(replacement.AskedTrustDigest)) {
		return OwnerModelReplacement{}, false
	}
	return replacement, true
}

func validModelAlias(value string) bool {
	return value != "" && len(value) <= 256 && value == strings.TrimSpace(value) && !hasControl(value)
}

var launchGenerationPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func validLaunchGeneration(value string) bool {
	return launchGenerationPattern.MatchString(value)
}

func validModelChangeShape(q AnswerRequest) bool {
	return validModelChangeAction(q, ActionChangeModel, "question")
}

func validModelChangeExecutionShape(q AnswerRequest) bool {
	return validModelChangeAction(q, ActionChangeModelExecute, "execute")
}

func validModelChangeAction(q AnswerRequest, action, kind string) bool {
	generationValid := q.Generation == ""
	if action == ActionChangeModelExecute {
		generationValid = validLaunchGeneration(q.Generation)
	}
	return q.Action == action && q.Item == "" && q.Option == "" && validOwnerActionID(q.ActionID) &&
		q.Kind == kind && validHandle(q.Handle) && q.Handle != reservedHuman &&
		(q.Session == "" || validHandle(q.Session)) && validModelAlias(q.Model) &&
		(q.CurrentModel == "" || validModelAlias(q.CurrentModel)) &&
		q.Text == "" && generationValid && (q.Payload == "" || ConfirmedModelTrustDigest(q) != "") &&
		q.Reason == "" && q.Disposition == "" && q.PR == "" && q.Expect == ""
}

func validOwnerModelChange(request OwnerModelChange) bool {
	return request.IdentityObservedAt == "" && request.RecordCreatedUTC == "" &&
		validHandle(request.Lead) && request.Lead != request.Handle && request.Lead != reservedHuman &&
		validModelChangeShape(AnswerRequest{Action: ActionChangeModel, ActionID: "A-00000000-000000000000",
			Session: request.Session, Handle: request.Handle, Model: request.Model, CurrentModel: request.CurrentModel, Kind: "question"})
}

func ownerRecipientThread(recipient string) string {
	left, right := recipient, reservedHuman
	if right < left {
		left, right = right, left
	}
	return "p2p/" + left + "__" + right
}

func modelChangeFingerprint(q AnswerRequest) string {
	raw, _ := json.Marshal(struct {
		Version                 int
		Action, Session, Handle string
		Kind, Text              string
		Model, CurrentModel     string
		Generation              string `json:",omitempty"`
		TrustDigest             string `json:",omitempty"`
	}{ownerActionRecordVersion, q.Action, q.Session, q.Handle, q.Kind, q.Text, q.Model, q.CurrentModel, q.Generation, ConfirmedModelTrustDigest(q)})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ValidateModelChange accepts only a fixed-form named model change. Owner
// prose and an empty target are refused; model history keeps the old value.
func ValidateModelChange(q AnswerRequest) bool {
	return validModelChangeShape(q) && len(q.Text) <= answerTextMaxBytes
}

// ValidateModelChangeExecution accepts the same checked model scope for a
// direct replacement instead of a lead question.
func ValidateModelChangeExecution(q AnswerRequest) bool {
	return validModelChangeExecutionShape(q) && len(q.Text) <= answerTextMaxBytes
}

func (s Store) lookupOwnerModelChange(q AnswerRequest) (OwnerActionRecord, bool, error) {
	record, found, err := s.readOwnerAction(q.ActionID)
	if err != nil || !found {
		return OwnerActionRecord{}, found, err
	}
	if record.ActionID != q.ActionID || record.Fingerprint != modelChangeFingerprint(q) ||
		record.Version != ownerActionRecordVersion {
		return OwnerActionRecord{}, true, ErrOwnerActionConflict
	}
	if record.ModelChange == nil || !validOwnerModelChange(*record.ModelChange) ||
		record.ModelChange.Session != q.Session || record.ModelChange.Handle != q.Handle ||
		record.ModelChange.Model != q.Model || record.ModelChange.CurrentModel != q.CurrentModel ||
		len(record.Payload) != 0 || record.Terminal && record.State != OwnerActionRefused {
		return OwnerActionRecord{}, true, ErrOwnerActionConflict
	}
	if record.State == OwnerActionRefused {
		if !record.Terminal || record.Result.Reason == "" || record.Result.ID != "" || record.Result.Indeterminate || record.Result.Replayed {
			return OwnerActionRecord{}, true, ErrOwnerSendIndeterminate
		}
		return record, true, nil
	}
	if record.State != OwnerActionPending && record.State != OwnerSendSent {
		return OwnerActionRecord{}, true, ErrOwnerSendIndeterminate
	}
	if record.Result.Thread != "" && record.Result.Thread != ownerRecipientThread(record.ModelChange.Lead) {
		return OwnerActionRecord{}, true, ErrOwnerSendIndeterminate
	}
	if record.State == OwnerSendSent && (record.Result.ID == "" || record.Result.Recipient != record.ModelChange.Lead || record.Result.Thread == "") {
		return OwnerActionRecord{}, true, ErrOwnerSendIndeterminate
	}
	return record, true, nil
}

// LookupOwnerSend retains the model-request journal read for integration tests
// and older clients. Ordinary owner sends use LookupOwnerAction.
func (s Store) LookupOwnerSend(q AnswerRequest) (OwnerSendRecord, bool, error) {
	if q.Action == ActionChangeModel {
		return s.lookupOwnerModelChange(q)
	}
	return s.LookupOwnerAction(q)
}

// ResumeOwnerModelChange admits only the matching pending reservation.
// The caller rechecks live team history and the first question before resending.
func (s Store) ResumeOwnerModelChange(q AnswerRequest, recipient string) (OwnerActionRecord, bool, error) {
	if q.Action != ActionChangeModel {
		return OwnerActionRecord{}, false, ErrOwnerActionConflict
	}
	record, found, err := s.lookupOwnerModelChange(q)
	if err != nil || !found || record.State != OwnerActionPending || record.ModelChange == nil || record.ModelChange.Lead != recipient {
		return OwnerActionRecord{}, false, ErrOwnerSendIndeterminate
	}
	return record, false, nil
}

// ReserveOwnerSend stores the model scope before any declaration or message is
// changed. General owner actions reserve through ReserveOwnerAction instead.
func (s Store) ReserveOwnerSend(q AnswerRequest, recipient string) (OwnerSendRecord, bool, error) {
	if q.Action != ActionChangeModel {
		return s.ReserveOwnerAction(q, OwnerActionPending)
	}
	record, found, err := s.lookupOwnerModelChange(q)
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
	scope := OwnerModelChange{Session: q.Session, Handle: q.Handle, Model: q.Model, CurrentModel: q.CurrentModel, Lead: recipient}
	if !validOwnerModelChange(scope) {
		return OwnerActionRecord{}, false, ErrOwnerActionConflict
	}
	record = OwnerActionRecord{Version: ownerActionRecordVersion, ActionID: q.ActionID,
		Fingerprint: modelChangeFingerprint(q), State: OwnerActionPending, ModelChange: &scope}
	if err := s.writeOwnerAction(record); err != nil {
		return OwnerActionRecord{}, false, fmt.Errorf("reserve owner action: %w", err)
	}
	return record, false, nil
}

// CompleteOwnerSend retains exact model-recipient validation at the journal
// boundary. The command path's interpreter applies the same delivery check.
func (s Store) CompleteOwnerSend(q AnswerRequest, result AnswerResult) error {
	if q.Action != ActionChangeModel {
		return s.CommitOwnerAction(q, OwnerActionPending, OwnerSendSent, result, nil, false)
	}
	record, found, err := s.lookupOwnerModelChange(q)
	if err != nil {
		return err
	}
	if !found || record.State != OwnerActionPending || result.ID == "" || result.Thread != ownerRecipientThread(record.ModelChange.Lead) || result.Recipient != record.ModelChange.Lead {
		return errors.New("owner model-change reservation changed before completion")
	}
	result.Replayed, result.Indeterminate, result.Reason, result.CheckThread = false, false, "", ""
	return s.CommitOwnerAction(q, OwnerActionPending, OwnerSendSent, result, nil, false)
}
