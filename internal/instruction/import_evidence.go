package instruction

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func decodeImportEvidence(message thread.Entry) (*ImportEvidence, error) {
	raw, present := message.Context[ImportContext]
	if !present {
		return nil, nil
	}
	if message.Kind != format.KindStatus || message.From != thread.HumanHandle || message.FromProject != "" ||
		!slices.Equal(message.To, []string{thread.HumanHandle}) || message.Thread != CaptureThread ||
		message.Notify != format.NotifyPassive || message.Priority != format.PriorityLow {
		return nil, fmt.Errorf("%w: imported evidence has a native authority shape", ErrInvalidProof)
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var version struct {
		Schema int `json:"schema"`
	}
	if err := json.Unmarshal(data, &version); err != nil {
		return nil, fmt.Errorf("%w: invalid owner_import schema: %v", ErrInvalidProof, err)
	}
	if version.Schema != importEvidenceSchema {
		return nil, fmt.Errorf("%w: owner_import schema %d", ErrUnsupportedProof, version.Schema)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var evidence ImportEvidence
	if err := decoder.Decode(&evidence); err != nil {
		return nil, fmt.Errorf("%w: invalid owner_import: %v", ErrInvalidProof, err)
	}
	if _, err := importOwnerNumber(evidence.Record); err != nil {
		return nil, fmt.Errorf("%w: imported identity or stored facts do not match", ErrInvalidProof)
	}
	if evidence.Role != importRoleRecord || evidence.Record.Kind != ImportKindOwnerRecord ||
		!importSourcePattern.MatchString(evidence.Source) || !json.Valid([]byte(evidence.Record.SourceRecord)) ||
		evidence.Record.SourceRecordSHA256 != Digest(evidence.Record.SourceRecord) ||
		!validImportState(evidence.Record.RecordKind, evidence.Record.State) || evidence.Record.Words != message.Body ||
		evidence.Record.CreatedAt != message.Created || CanonicalImportID(evidence.Source, evidence.Record, evidence.Role, message.Created) != message.ID ||
		!slices.Contains(message.Labels, "pinned") {
		return nil, fmt.Errorf("%w: imported identity or stored facts do not match", ErrInvalidProof)
	}
	if evidence.SuccessorID != "" && (len(message.Refs) != 1 || message.Refs[0] != evidence.SuccessorID) {
		return nil, fmt.Errorf("%w: imported successor does not match refs", ErrInvalidProof)
	}
	return &evidence, nil
}

func initialImportedLifecycle(record Record) Lifecycle {
	evidence := record.Import
	state := evidence.Record.State
	if state == "answered" {
		state = StateDone
	}
	lifecycle := Lifecycle{
		State: state, Type: evidence.Record.RecordKind, CurrentID: record.MessageID,
		Reason: evidence.Record.DeviationReason, SuccessorID: evidence.SuccessorID,
		Imported: &ImportedLifecycle{Source: evidence.Source + ":" + evidence.Snapshot, ImportedAt: evidence.ImportedAt},
	}
	for _, promise := range evidence.Record.Promises {
		projected := Promise{Number: promise.Number, Text: promise.Text, Trigger: promise.Trigger,
			State: promise.State, Due: promise.Due, ClosedAt: promise.ClosedAt, CloseReason: promise.CloseReason}
		for _, redate := range promise.History {
			projected.History = append(projected.History, PromiseRedate{PreviousDue: redate.PreviousDue,
				Reason: redate.Reason, RedatedAt: redate.RedatedAt, EscalationID: redate.EscalationLegacyID})
		}
		lifecycle.Promises = append(lifecycle.Promises, projected)
	}
	return lifecycle
}
