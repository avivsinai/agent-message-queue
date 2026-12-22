package instruction

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	ImportSchemaV2             = "amq/owner-history-import/v2"
	importIdentityNamespace    = "amq/owner-history-identity/v1"
	ImportContext              = "owner_import"
	StandingOrderImportContext = "standing_order_import"
	ImportKindOwnerRecord      = "owner_record"
	ImportKindStandingOrder    = "standing_order"
	importEvidenceSchema       = 1
	importRoleRecord           = "record"
	maxImportBundleBytes       = 64 << 20
	maxImportRecords           = 10000
)

var (
	ErrImportConflict   = errors.New("owner history import conflict")
	errImportRoot       = errors.New("owner history import root is not ready")
	ErrUnsupportedProof = errors.New("unsupported owner proof")
	importSourcePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
)

// ImportSource identifies one immutable external snapshot. System, not the
// snapshot revision, is the stable identity namespace used across exports.
type ImportSource struct {
	System     string `json:"system"`
	Snapshot   string `json:"snapshot"`
	ExportedAt string `json:"exported_at"`
}

// ImportBundle is the generic interchange format. SourceRecord is opaque JSON
// text: core validates its digest but never interprets old-tool fields.
type ImportBundle struct {
	Schema  string         `json:"schema"`
	Source  ImportSource   `json:"source"`
	Records []ImportRecord `json:"records"`

	digest string
}

// ImportRecord contains only typed, source-neutral facts used by AMQ.
type ImportRecord struct {
	Kind               string          `json:"kind"`
	LegacyID           string          `json:"legacy_id"`
	Number             int             `json:"number"`
	CreatedAt          string          `json:"created_at"`
	RecordKind         string          `json:"record_kind"`
	State              string          `json:"state"`
	Words              string          `json:"words"`
	SuccessorLegacyID  string          `json:"successor_legacy_id,omitempty"`
	Scope              string          `json:"scope,omitempty"`
	Gate               string          `json:"gate,omitempty"`
	DeviationReason    string          `json:"deviation_reason,omitempty"`
	Accepted           bool            `json:"accepted,omitempty"`
	Promises           []ImportPromise `json:"promises,omitempty"`
	ClosedAt           string          `json:"closed_at,omitempty"`
	CloseReason        string          `json:"close_reason,omitempty"`
	SourceRecord       string          `json:"source_record"`
	SourceRecordSHA256 string          `json:"source_record_sha256"`
}

// ImportPromise and ImportPromiseRedate preserve historical commitments
// without creating native promise actions or assignee authority.
type ImportPromise struct {
	Number      int                   `json:"number"`
	Text        string                `json:"text"`
	Trigger     string                `json:"trigger,omitempty"`
	Due         string                `json:"due"`
	State       string                `json:"state"`
	History     []ImportPromiseRedate `json:"history,omitempty"`
	ClosedAt    string                `json:"closed_at,omitempty"`
	CloseReason string                `json:"close_reason,omitempty"`
}

type ImportPromiseRedate struct {
	PreviousDue        string `json:"previous_due"`
	Reason             string `json:"reason"`
	RedatedAt          string `json:"redated_at"`
	EscalationLegacyID string `json:"escalation_legacy_id,omitempty"`
}

// ImportEvidence is stored on the immutable status message. ImportedAt is
// operational metadata and is deliberately excluded from replay comparison.
type ImportEvidence struct {
	Schema      int          `json:"schema"`
	Source      string       `json:"source"`
	Snapshot    string       `json:"snapshot"`
	ExportedAt  string       `json:"exported_at"`
	Role        string       `json:"role"`
	Record      ImportRecord `json:"record"`
	SuccessorID string       `json:"successor_id,omitempty"`
	ImportedAt  string       `json:"imported_at"`
}

// ImportedLifecycle marks history in the owner projection. It is not a
// promotion and grants no assignee, approval, clock, or execution authority.
type ImportedLifecycle struct {
	Source     string `json:"source"`
	ImportedAt string `json:"imported_at"`
}

// ImportPlan summarizes source records and whether identical evidence is
// already stored. Planning never mutates the root.
type ImportPlan struct {
	Created    int
	Skipped    int
	SourceOnly int
	Records    []ImportPlanRecord

	resumePending bool
}

// ImportPlanRecord is the owner-visible part of one planned write.
type ImportPlanRecord struct {
	LegacyID     string `json:"legacy_id"`
	CanonicalID  string `json:"canonical_id"`
	RecordKind   string `json:"record_kind"`
	State        string `json:"state"`
	Words        string `json:"words,omitempty"`
	Scope        string `json:"scope,omitempty"`
	Disposition  string `json:"disposition,omitempty"`
	WithdrawalID string `json:"withdrawal_id,omitempty"`
	NoticeCount  int    `json:"notice_count,omitempty"`
	Write        bool   `json:"write"`

	source         ImportSource
	record         ImportRecord
	message        format.Message
	data           []byte
	withdrawal     *format.Message
	withdrawalData []byte
	noticeAction   string
	noticeStamp    string
}

// NoticeAction reports the live notice this standing-order record needs.
// It is empty for OR records, source-only records, and closed fresh history.
func (r ImportPlanRecord) NoticeAction() string { return r.noticeAction }

// NoticeTimestamp returns the current run's ID timestamp shared by this
// record's notices. It is separate from the historical Created timestamp.
func (r ImportPlanRecord) NoticeTimestamp() (time.Time, error) {
	parsed, err := time.Parse(fsq.IDStampLayout, r.noticeStamp)
	if err != nil {
		return time.Time{}, err
	}
	return parsed.UTC(), nil
}

// ReadImportDigest authenticates the exact bundle selected by the owner
// before any queue root is opened or any source semantics are accepted.
func ReadImportDigest(r io.Reader, expectedSHA256 string) (ImportBundle, error) {
	if len(expectedSHA256) != sha256.Size*2 {
		return ImportBundle{}, errors.New("expected bundle SHA-256 must be 64 hexadecimal characters")
	}
	if _, err := hex.DecodeString(expectedSHA256); err != nil {
		return ImportBundle{}, errors.New("expected bundle SHA-256 must be 64 hexadecimal characters")
	}
	data, err := io.ReadAll(io.LimitReader(r, maxImportBundleBytes+1))
	if err != nil {
		return ImportBundle{}, err
	}
	digest := sha256.Sum256(data)
	if hex.EncodeToString(digest[:]) != strings.ToLower(expectedSHA256) {
		return ImportBundle{}, fmt.Errorf("%w: bundle SHA-256 does not match --expect-sha256", ErrImportConflict)
	}
	bundle, err := readImportBytes(data, nil)
	if err != nil {
		return ImportBundle{}, err
	}
	bundle.digest = strings.ToLower(expectedSHA256)
	return bundle, nil
}

func importBundleDigest(bundle ImportBundle) string {
	if bundle.digest != "" {
		return bundle.digest
	}
	encoded, _ := json.Marshal(bundle)
	return Digest(string(encoded))
}

func readImportBytes(data []byte, readErr error) (ImportBundle, error) {
	if readErr != nil {
		return ImportBundle{}, readErr
	}
	if len(data) > maxImportBundleBytes {
		return ImportBundle{}, fmt.Errorf("import bundle exceeds %d bytes", maxImportBundleBytes)
	}
	if err := format.RejectDuplicateJSONKeysFold(data, "import"); err != nil {
		return ImportBundle{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var bundle ImportBundle
	if err := decoder.Decode(&bundle); err != nil {
		return ImportBundle{}, fmt.Errorf("decode import bundle: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return ImportBundle{}, errors.New("import bundle has a trailing JSON value")
	}
	return bundle, nil
}

// CanonicalImportID returns a deterministic timestamp ID. The suffix is the
// stable identity; timestamp changes are conflicts, not new source records.
func CanonicalImportID(system string, record ImportRecord, role, createdAt string) string {
	created, err := time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return ""
	}
	number, err := importRecordNumber(record)
	if err != nil {
		return ""
	}
	identity, _ := json.Marshal([]string{importIdentityNamespace, system, record.Kind, strconv.FormatUint(number, 10), role})
	digest := sha256.Sum256(identity)
	return created.UTC().Format(fsq.IDStampLayout) + "_import_" + hex.EncodeToString(digest[:8])
}

func importSuffix(system string, record ImportRecord, role string) string {
	id := CanonicalImportID(system, record, role, time.Unix(0, 0).UTC().Format(time.RFC3339Nano))
	return id[strings.Index(id, "_import_"):]
}

// PlanImportAt validates the full bundle and compares existing stored facts.
// It takes no locks and writes no files, cache entries, or reservations.
// It uses reservedStamp only to classify a newly written withdrawal.
// Stored withdrawals keep their fresh-history decision. New files get the
// current run's ID time; existing files keep their IDs through stable suffixes.
func PlanImportAt(root *fsq.DeliveryRoot, bundle ImportBundle, reservedStamp time.Time) (ImportPlan, error) {
	if reservedStamp.IsZero() {
		return ImportPlan{}, errors.New("standing-order import timestamp is required")
	}
	if err := validateImportBundle(bundle, time.Now()); err != nil {
		return ImportPlan{}, err
	}
	byNumber := make(map[uint64]ImportRecord, len(bundle.Records))
	wanted := make(map[string]struct{}, len(bundle.Records))
	hasStandingOrders := false
	for _, record := range bundle.Records {
		if record.Kind == ImportKindStandingOrder {
			hasStandingOrders = true
			continue
		}
		number, _ := importOwnerNumber(record)
		byNumber[number] = record
		wanted[importSuffix(bundle.Source.System, record, importRoleRecord)] = struct{}{}
	}
	storedBySuffix, err := readImportIndex(root, wanted)
	if err != nil {
		return ImportPlan{}, err
	}
	var standingState standingOrderImportState
	var standingPredecessors map[uint64]uint64
	resumePending := false
	if hasStandingOrders {
		resumePending, err = displayid.ImportPending(root, importBundleDigest(bundle))
		if err != nil {
			return ImportPlan{}, err
		}
		standingState, err = readStandingOrderImportState(root)
		if err != nil {
			return ImportPlan{}, err
		}
		standingPredecessors = standingOrderImportPredecessors(bundle)
	}
	plan := ImportPlan{Records: make([]ImportPlanRecord, 0, len(bundle.Records)), resumePending: resumePending}
	writeStamp := time.Now().UTC()
	for _, record := range bundle.Records {
		if record.Kind == ImportKindStandingOrder {
			planned, err := planStandingOrderImportRecord(bundle, record, standingState, standingPredecessors, reservedStamp, writeStamp, resumePending)
			if err != nil {
				return ImportPlan{}, err
			}
			if planned.Disposition == "source_only" {
				plan.SourceOnly++
			} else if planned.Write {
				plan.Created++
			} else {
				plan.Skipped++
			}
			plan.Records = append(plan.Records, planned)
			continue
		}
		message, err := newImportMessage(bundle.Source, record, time.Now().UTC())
		if err != nil {
			return ImportPlan{}, err
		}
		if record.SuccessorLegacyID != "" {
			number, _ := ownerAliasNumber(record.SuccessorLegacyID)
			successor, found := byNumber[number]
			if !found {
				return ImportPlan{}, fmt.Errorf("successor %s must name a record in the same bundle", record.SuccessorLegacyID)
			}
			successorID := CanonicalImportID(bundle.Source.System, successor, importRoleRecord, successor.CreatedAt)
			message.Header.Refs = []string{successorID}
			message.Header.Context[ImportContext].(map[string]any)["successor_id"] = successorID
		}
		stored, found := storedBySuffix[importSuffix(bundle.Source.System, record, importRoleRecord)]
		write := !found
		if found && !sameImportFacts(stored, message) {
			return ImportPlan{}, fmt.Errorf("%w: %s already has different stored facts", ErrImportConflict, record.LegacyID)
		}
		if write {
			plan.Created++
		} else {
			plan.Skipped++
		}
		data, err := message.MarshalPreserveBody()
		if err != nil {
			return ImportPlan{}, err
		}
		planRecord := ImportPlanRecord{LegacyID: record.LegacyID, CanonicalID: message.Header.ID,
			RecordKind: record.RecordKind, State: record.State, Write: write, source: bundle.Source, record: record, message: message, data: data}
		if record.State == StateOpen {
			planRecord.Words = record.Words
		}
		plan.Records = append(plan.Records, planRecord)
	}
	return plan, nil
}

func validateImportBundle(bundle ImportBundle, now time.Time) error {
	if bundle.Schema != ImportSchemaV2 {
		return fmt.Errorf("unsupported import schema %q", bundle.Schema)
	}
	if !importSourcePattern.MatchString(bundle.Source.System) || strings.TrimSpace(bundle.Source.Snapshot) == "" || len(bundle.Source.Snapshot) > 128 || strings.ContainsFunc(bundle.Source.Snapshot, format.IsControl) {
		return errors.New("invalid import source")
	}
	exportedAt, err := importTime(bundle.Source.ExportedAt)
	if err != nil || exportedAt.After(now.Add(60*time.Second)) {
		return errors.New("invalid or future export time")
	}
	if len(bundle.Records) == 0 || len(bundle.Records) > maxImportRecords {
		return fmt.Errorf("import record count must be between 1 and %d", maxImportRecords)
	}
	seen := map[string]bool{}
	for _, record := range bundle.Records {
		if record.Kind == ImportKindStandingOrder {
			if err := validateStandingOrderImportRecord(record, seen, exportedAt); err != nil {
				return err
			}
			continue
		}
		if record.Kind != ImportKindOwnerRecord {
			return fmt.Errorf("import kind %q is not supported", record.Kind)
		}
		number, err := importOwnerNumber(record)
		if err != nil {
			return err
		}
		if record.Scope != "" || record.Gate != "" {
			return fmt.Errorf("%s: scope and gate belong only to standing orders", record.LegacyID)
		}
		key := record.Kind + ":" + strconv.FormatUint(number, 10)
		if seen[key] {
			return fmt.Errorf("duplicate owner-record number %d", number)
		}
		seen[key] = true
		createdAt, err := importTime(record.CreatedAt)
		if err != nil || createdAt.After(exportedAt) {
			return fmt.Errorf("%s: created_at must be at or before exported_at", record.LegacyID)
		}
		switch record.RecordKind {
		case TypeInstruction, TypeDecision, "question", "ack":
		default:
			return fmt.Errorf("%s: unsupported record_kind %q", record.LegacyID, record.RecordKind)
		}
		if !validImportState(record.RecordKind, record.State) {
			return fmt.Errorf("%s: state %q is invalid for %s", record.LegacyID, record.State, record.RecordKind)
		}
		if strings.TrimSpace(record.Words) == "" {
			return fmt.Errorf("%s: words are required", record.LegacyID)
		}
		if record.State == StateSuperseded && record.SuccessorLegacyID == "" || record.State != StateSuperseded && record.SuccessorLegacyID != "" {
			return fmt.Errorf("%s: successor_legacy_id is required only for superseded state", record.LegacyID)
		}
		if record.SuccessorLegacyID != "" {
			successor, ok := ownerAliasNumber(record.SuccessorLegacyID)
			if !ok {
				return fmt.Errorf("%s: successor_legacy_id %q is not an owner-record alias", record.LegacyID, record.SuccessorLegacyID)
			}
			if successor == number {
				return fmt.Errorf("%s: cannot supersede itself", record.LegacyID)
			}
		}
		if record.State == StateDeviated && strings.TrimSpace(record.DeviationReason) == "" || record.State != StateDeviated && record.DeviationReason != "" {
			return fmt.Errorf("%s: deviation_reason is required only for deviated state", record.LegacyID)
		}
		if record.Accepted && record.State != StateDeviated {
			return fmt.Errorf("%s: accepted is valid only for deviated state", record.LegacyID)
		}
		if err := validateOptionalImportTime(record.ClosedAt, createdAt, exportedAt); err != nil {
			return fmt.Errorf("%s: closed_at: %w", record.LegacyID, err)
		}
		if err := validateImportPromises(record, createdAt, exportedAt); err != nil {
			return err
		}
		if !json.Valid([]byte(record.SourceRecord)) || Digest(record.SourceRecord) != record.SourceRecordSHA256 {
			return fmt.Errorf("%s: source_record or its SHA-256 is invalid", record.LegacyID)
		}
	}
	return validateStandingOrderImportLinks(bundle)
}

func ownerAliasNumber(alias string) (uint64, bool) {
	kind, number, _, err := displayid.Parse(alias)
	return number, err == nil && kind == displayid.KindOwnerRecord
}

func importOwnerNumber(record ImportRecord) (uint64, error) {
	number, ok := ownerAliasNumber(record.LegacyID)
	if !ok || record.Number < 1 || number != uint64(record.Number) {
		return 0, fmt.Errorf("legacy ID %q and number %d disagree", record.LegacyID, record.Number)
	}
	return number, nil
}

func validImportState(kind, state string) bool {
	switch kind {
	case TypeInstruction, TypeDecision:
		return state == StateOpen || state == StateDone || state == StateDeviated || state == StateSuperseded || state == StateWithdrawn
	case "question":
		return state == StateOpen || state == "answered" || state == StateSuperseded || state == StateWithdrawn
	case "ack":
		return state == StateOpen || state == "answered" || state == StateSuperseded
	default:
		return false
	}
}

func validateImportPromises(record ImportRecord, createdAt, exportedAt time.Time) error {
	if len(record.Promises) > 0 && record.RecordKind != TypeInstruction && record.RecordKind != TypeDecision {
		return fmt.Errorf("%s: promises belong to an instruction or decision", record.LegacyID)
	}
	for index, promise := range record.Promises {
		if promise.Number != index+1 || strings.TrimSpace(promise.Text) == "" || len(promise.Text) > MaxPromiseTextBytes || len(promise.Trigger) > MaxPromiseTextBytes {
			return fmt.Errorf("%s: invalid promise number or text", record.LegacyID)
		}
		if _, err := importTime(promise.Due); err != nil {
			return fmt.Errorf("%s: promise due: %w", record.LegacyID, err)
		}
		if promise.State != PromiseStateOpen && promise.State != PromiseStateDone {
			return fmt.Errorf("%s: invalid promise state", record.LegacyID)
		}
		if promise.State == PromiseStateDone && promise.ClosedAt == "" {
			return fmt.Errorf("%s: a closed promise needs closed_at", record.LegacyID)
		}
		if err := validateOptionalImportTime(promise.ClosedAt, createdAt, exportedAt); err != nil {
			return fmt.Errorf("%s: promise closed_at: %w", record.LegacyID, err)
		}
		for _, redate := range promise.History {
			if _, err := importTime(redate.PreviousDue); err != nil {
				return fmt.Errorf("%s: promise previous_due: %w", record.LegacyID, err)
			}
			if strings.TrimSpace(redate.Reason) == "" {
				return fmt.Errorf("%s: promise re-date reason is required", record.LegacyID)
			}
			at, err := importTime(redate.RedatedAt)
			if err != nil || at.Before(createdAt) || at.After(exportedAt) {
				return fmt.Errorf("%s: invalid promise re-date time", record.LegacyID)
			}
		}
	}
	return nil
}

func validateOptionalImportTime(value string, createdAt, exportedAt time.Time) error {
	if value == "" {
		return nil
	}
	at, err := importTime(value)
	if err != nil || at.Before(createdAt) || at.After(exportedAt) {
		return errors.New("must be between created_at and exported_at")
	}
	return nil
}

func importTime(value string) (time.Time, error) {
	if value == "" || strings.TrimSpace(value) != value {
		return time.Time{}, errors.New("time is required")
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, err
	}
	return parsed, nil
}

func newImportMessage(source ImportSource, record ImportRecord, importedAt time.Time) (format.Message, error) {
	evidence := ImportEvidence{Schema: importEvidenceSchema, Source: source.System, Snapshot: source.Snapshot,
		ExportedAt: source.ExportedAt, Role: importRoleRecord, Record: record, ImportedAt: importedAt.UTC().Format(time.RFC3339Nano)}
	raw, err := json.Marshal(evidence)
	if err != nil {
		return format.Message{}, err
	}
	var context map[string]any
	if err := json.Unmarshal(raw, &context); err != nil {
		return format.Message{}, err
	}
	id := CanonicalImportID(source.System, record, importRoleRecord, record.CreatedAt)
	if id == "" {
		return format.Message{}, fmt.Errorf("%s: invalid imported identity", record.LegacyID)
	}
	message := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: id, From: thread.HumanHandle, To: []string{thread.HumanHandle},
		Thread: CaptureThread, Created: record.CreatedAt, Notify: format.NotifyPassive,
		Priority: format.PriorityLow, Kind: format.KindStatus, Labels: []string{"pinned"},
		Context: map[string]any{ImportContext: context},
	}, Body: record.Words}
	data, err := message.MarshalPreserveBody()
	if err != nil {
		return format.Message{}, err
	}
	if len(data) > format.MaxMessageSize {
		return format.Message{}, fmt.Errorf("%s: imported message exceeds %d bytes", record.LegacyID, format.MaxMessageSize)
	}
	return message, nil
}

func readImportIndex(root *fsq.DeliveryRoot, wanted map[string]struct{}) (map[string]format.Message, error) {
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	entries, err := root.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s is missing", errImportRoot, dir)
		}
		return nil, fmt.Errorf("read owner outbox %s: %w", dir, err)
	}
	found := make(map[string]format.Message)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name, isMessage := strings.CutSuffix(entry.Name(), ".md")
		if !isMessage {
			continue
		}
		marker := strings.LastIndex(name, "_import_")
		if marker < 0 {
			continue
		}
		suffix := name[marker:]
		if _, ok := wanted[suffix]; !ok {
			continue
		}
		if _, exists := found[suffix]; exists {
			return nil, fmt.Errorf("%w: multiple messages share %s", ErrImportConflict, suffix)
		}
		message, err := format.ReadMessageFileRoot(root, dir+"/"+entry.Name())
		if err != nil {
			return nil, err
		}
		found[suffix] = message
	}
	return found, nil
}

func sameImportFacts(stored, expected format.Message) bool {
	stored = importFacts(stored)
	expected = importFacts(expected)
	return reflect.DeepEqual(stored, expected)
}

func importFacts(message format.Message) format.Message {
	evidence, ok := message.Header.Context[ImportContext].(map[string]any)
	if !ok {
		return message
	}
	message.Header.Context = maps.Clone(message.Header.Context)
	evidence = maps.Clone(evidence)
	// Export and import times describe this operational run, not source facts.
	// A later identical export therefore preserves the first stored evidence.
	delete(evidence, "imported_at")
	delete(evidence, "snapshot")
	delete(evidence, "exported_at")
	if record, ok := evidence["record"].(map[string]any); ok {
		record = maps.Clone(record)
		delete(record, "legacy_id")
		delete(record, "successor_legacy_id")
		evidence["record"] = record
	}
	message.Header.Context[ImportContext] = evidence
	return message
}
