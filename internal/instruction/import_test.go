package instruction

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type importFixture struct {
	root *fsq.DeliveryRoot
}

func newImportFixture(t *testing.T) importFixture {
	t.Helper()
	path := t.TempDir()
	if err := fsq.EnsureRootDirs(path); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := root.EnsureAgentDirsSynced(thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	return importFixture{root: root}
}

func testImportLegacyID(number int) string {
	return "OR-" + strconv.Itoa(number)
}

func opaqueImportJSON(t *testing.T, value string) (string, string) {
	t.Helper()
	return value, Digest(value)
}

func testImportBundle(t *testing.T) ImportBundle {
	t.Helper()
	raw, rawDigest := opaqueImportJSON(t, `{"large_integer":123456789012345678901234567890}`)
	answerRaw, answerDigest := opaqueImportJSON(t, `{"note":"done"}`)
	return ImportBundle{
		Schema: ImportSchemaV2,
		Source: ImportSource{System: "example", Snapshot: "source-1", ExportedAt: "2026-01-02T03:04:05Z"},
		Records: []ImportRecord{
			{
				Kind: ImportKindOwnerRecord, LegacyID: testImportLegacyID(9001), Number: 9001,
				CreatedAt: "2026-01-01T00:00:00Z", RecordKind: TypeInstruction, State: StateOpen,
				Words: "first line\r\nsecond line with trailing space \n",
				Promises: []ImportPromise{{
					Number: 1, Text: "finish exactly", Trigger: "when ready", Due: "2026-01-03T00:00:00Z", State: PromiseStateOpen,
					History: []ImportPromiseRedate{{PreviousDue: "2026-01-02T00:00:00Z", Reason: "one more day", RedatedAt: "2026-01-02T01:00:00Z", EscalationLegacyID: "N9001"}},
				}},
				SourceRecord: raw, SourceRecordSHA256: rawDigest,
			},
			{
				Kind: ImportKindOwnerRecord, LegacyID: testImportLegacyID(9002), Number: 9002,
				CreatedAt: "2026-01-01T02:00:00Z", RecordKind: "ack", State: "answered",
				Words: "understood", ClosedAt: "2026-01-01T03:00:00Z",
				SourceRecord: answerRaw, SourceRecordSHA256: answerDigest,
			},
		},
	}
}

func encodeImportBundle(t *testing.T, bundle ImportBundle) string {
	t.Helper()
	data, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestImportORCommitsInertLosslessHistory(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testImportBundle(t)
	parsed, err := ReadImport(strings.NewReader(encodeImportBundle(t, bundle)))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := PlanImport(fixture.root, parsed)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Created != 2 || plan.Skipped != 0 {
		t.Fatalf("plan counts = created %d skipped %d", plan.Created, plan.Skipped)
	}
	if err := CommitImport(fixture.root, plan); err != nil {
		t.Fatal(err)
	}

	openID := CanonicalImportID(parsed.Source.System, bundle.Records[0], "record", bundle.Records[0].CreatedAt)
	record, lifecycle, err := Project(fixture.root, "", openID)
	if err != nil {
		t.Fatal(err)
	}
	if record.Kind != format.KindStatus || record.Words != bundle.Records[0].Words || record.Import == nil {
		t.Fatalf("imported record = %#v", record)
	}
	if record.Import.Record.SourceRecord != bundle.Records[0].SourceRecord {
		t.Fatalf("opaque source changed: %q", record.Import.Record.SourceRecord)
	}
	if verification := record.Verify(); verification.OwnerVerified || verification.State != "imported_evidence" {
		t.Fatalf("verification = %#v", verification)
	}
	if lifecycle.State != StateOpen || lifecycle.Type != TypeInstruction || lifecycle.PromotionID != "" || lifecycle.PromotedAt != "" || lifecycle.PromotedBy != "" || lifecycle.Assignee != "" {
		t.Fatalf("imported lifecycle = %#v", lifecycle)
	}
	if lifecycle.Imported == nil || lifecycle.Imported.Source != "example:source-1" || len(lifecycle.Promises) != 1 {
		t.Fatalf("import metadata/promises = %#v", lifecycle)
	}
	if got := lifecycle.Promises[0].History[0].EscalationID; got != "N9001" {
		t.Fatalf("escalation evidence = %q", got)
	}

	answeredID := CanonicalImportID(parsed.Source.System, bundle.Records[1], "record", bundle.Records[1].CreatedAt)
	_, answered, err := Project(fixture.root, "", answeredID)
	if err != nil || answered.State != StateDone {
		t.Fatalf("answered lifecycle = %#v, %v", answered, err)
	}
	open, err := ProjectOpen(fixture.root)
	if err != nil || len(open) != 1 || open[0].Record.MessageID != openID {
		t.Fatalf("open imports = %#v, %v", open, err)
	}

	replay, err := PlanImport(fixture.root, parsed)
	if err != nil || replay.Created != 0 || replay.Skipped != 2 {
		t.Fatalf("replay = %#v, %v", replay, err)
	}
	if err := CommitImport(fixture.root, replay); err != nil {
		t.Fatal(err)
	}
	newSnapshot := parsed
	newSnapshot.Source.Snapshot = "source-2"
	snapshotReplay, err := PlanImport(fixture.root, newSnapshot)
	if err != nil || snapshotReplay.Created != 0 || snapshotReplay.Skipped != 2 {
		t.Fatalf("snapshot replay = %#v, %v", snapshotReplay, err)
	}
	stored, err := Lookup(fixture.root, fixture.root.Base(), openID)
	if err != nil || stored.Import.Snapshot != "source-1" || stored.Import.ExportedAt != bundle.Source.ExportedAt {
		t.Fatalf("stored source metadata = %#v, %v", stored.Import, err)
	}
	entries, err := os.ReadDir(filepath.Join(fixture.root.Base(), "agents", thread.HumanHandle, "inbox", "new"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("unread imports = %v, %v", entries, err)
	}
}

func TestImportORRejectsChangedFactsAndTimestamp(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testImportBundle(t)
	plan, err := PlanImport(fixture.root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(fixture.root, plan); err != nil {
		t.Fatal(err)
	}

	changedWords := bundle
	changedWords.Records = append([]ImportRecord(nil), bundle.Records...)
	changedWords.Records[0].Words = "changed"
	if _, err := PlanImport(fixture.root, changedWords); !errors.Is(err, ErrImportConflict) {
		t.Fatalf("changed words error = %v", err)
	}
	changedTime := bundle
	changedTime.Records = append([]ImportRecord(nil), bundle.Records...)
	changedTime.Records[0].CreatedAt = "2026-01-01T00:00:01Z"
	if _, err := PlanImport(fixture.root, changedTime); !errors.Is(err, ErrImportConflict) {
		t.Fatalf("changed timestamp error = %v", err)
	}
}

func TestImportORValidationAndDryRunWriteNothing(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testImportBundle(t)
	bundle.Records[0].State = StateSuperseded
	bundle.Records[0].SuccessorLegacyID = testImportLegacyID(9999)
	if _, err := PlanImport(fixture.root, bundle); err == nil || !strings.Contains(err.Error(), "same bundle") {
		t.Fatalf("external successor error = %v", err)
	}

	future := testImportBundle(t)
	future.Records[0].CreatedAt = time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	if _, err := PlanImport(fixture.root, future); err == nil {
		t.Fatal("future import was accepted")
	}
	badDigest := testImportBundle(t)
	badDigest.Records[0].SourceRecordSHA256 = strings.Repeat("0", 64)
	if _, err := PlanImport(fixture.root, badDigest); err == nil {
		t.Fatal("bad source digest was accepted")
	}
	if _, err := ReadImport(strings.NewReader(`{"schema":"amq/owner-history-import/v2","schema":"amq/owner-history-import/v2"}`)); err == nil {
		t.Fatal("duplicate bundle key was accepted")
	}

	before := importFileList(t, fixture.root.Base())
	valid := testImportBundle(t)
	if _, err := PlanImport(fixture.root, valid); err != nil {
		t.Fatal(err)
	}
	after := importFileList(t, fixture.root.Base())
	if before != after {
		t.Fatalf("dry run changed files:\nbefore %s\nafter %s", before, after)
	}
}

func TestImportORFutureSchemaSkipsOnlyItsOwnRow(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testImportBundle(t)
	plan, err := PlanImport(fixture.root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(fixture.root, plan); err != nil {
		t.Fatal(err)
	}
	future := bundle.Records[0]
	future.LegacyID, future.Number = testImportLegacyID(9100), 9100
	message, _, err := newImportMessage(bundle.Source, future, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	evidence := message.Header.Context[ImportContext].(map[string]any)
	evidence["schema"] = 2
	evidence["future_field"] = true
	writeImportTestMessage(t, fixture, message)
	open, err := ProjectOpen(fixture.root)
	if err != nil || len(open) != 1 || open[0].Record.MessageID == message.Header.ID {
		t.Fatalf("future schema broke open rows: rows=%#v err=%v", open, err)
	}
}

func TestImportORRejectsChangedEnvelopeFields(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*format.Message)
	}{
		{name: "kind", mutate: func(message *format.Message) { message.Header.Kind = format.KindQuestion }},
		{name: "canonical ID", mutate: func(message *format.Message) { message.Header.ID += "_changed" }},
		{name: "words", mutate: func(message *format.Message) { message.Body = "changed words" }},
		{name: "pinned label", mutate: func(message *format.Message) { message.Header.Labels = nil }},
		{name: "successor refs", mutate: func(message *format.Message) {
			message.Header.Context[ImportContext].(map[string]any)["successor_id"] = "different"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newImportFixture(t)
			bundle := testImportBundle(t)
			plan, err := PlanImport(fixture.root, bundle)
			if err != nil {
				t.Fatal(err)
			}
			if err := CommitImport(fixture.root, plan); err != nil {
				t.Fatal(err)
			}
			future := bundle.Records[0]
			future.LegacyID, future.Number = testImportLegacyID(9100), 9100
			message, _, err := newImportMessage(bundle.Source, future, time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(&message)
			writeImportTestMessage(t, fixture, message)
			if _, err := Lookup(fixture.root, fixture.root.Base(), message.Header.ID); !errors.Is(err, ErrInvalidProof) {
				t.Fatalf("changed envelope error = %v", err)
			}
			open, openErr := ProjectOpen(fixture.root)
			if openErr == nil {
				for _, row := range open {
					if row.Record.MessageID == message.Header.ID {
						t.Fatalf("changed envelope appeared as imported row: %#v", row)
					}
				}
			}
		})
	}
}

func writeImportTestMessage(t *testing.T, fixture importFixture, message format.Message) {
	t.Helper()
	data, err := message.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	if err := fixture.root.WriteFileWholeExclusive(dir, message.Header.ID+".md", data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestImportORRejectsInboxOnlyEvidence(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testImportBundle(t)
	bundle.Records = bundle.Records[:1]
	plan, err := PlanImport(fixture.root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	record := plan.records[0]
	if _, err := fsq.DeliverToInbox(fixture.root, thread.HumanHandle, record.message.Header.ID+".md", record.data); err != nil {
		t.Fatal(err)
	}
	if _, err := Lookup(fixture.root, fixture.root.Base(), record.message.Header.ID); !errors.Is(err, ErrInvalidProof) {
		t.Fatalf("inbox-only imported evidence error = %v", err)
	}
}

func TestImportORAliasSpellingsShareOneIdentity(t *testing.T) {
	fixture := newImportFixture(t)
	padded := testImportBundle(t)
	padded.Records = padded.Records[:1]
	padded.Records[0].LegacyID = "OR-0" + strconv.Itoa(9001)
	plan, err := PlanImport(fixture.root, padded)
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(fixture.root, plan); err != nil {
		t.Fatal(err)
	}
	open, err := ProjectOpen(fixture.root)
	if err != nil || len(open) != 1 {
		t.Fatalf("padded alias broke open rows: rows=%d err=%v", len(open), err)
	}
	short := padded
	short.Records = append([]ImportRecord(nil), padded.Records...)
	short.Records[0].LegacyID = testImportLegacyID(9001)
	replay, err := PlanImport(fixture.root, short)
	if err != nil || replay.Created != 0 || replay.Skipped != 1 {
		t.Fatalf("short-alias replay = %#v, %v", replay, err)
	}
	stored, err := Lookup(fixture.root, fixture.root.Base(), plan.records[0].message.Header.ID)
	if err != nil || stored.Import.Record.LegacyID != padded.Records[0].LegacyID {
		t.Fatalf("replay replaced the first alias spelling: %#v, %v", stored.Import, err)
	}
	duplicate := padded
	duplicate.Records = []ImportRecord{padded.Records[0], padded.Records[0]}
	duplicate.Records[1].LegacyID = testImportLegacyID(9001)
	if _, err := PlanImport(fixture.root, duplicate); err == nil || !strings.Contains(err.Error(), "duplicate owner-record number") {
		t.Fatalf("alias-spelling duplicate error = %v", err)
	}
}

func TestImportORSuccessorUsesAliasNumber(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testImportBundle(t)
	bundle.Records[0].State = StateSuperseded
	bundle.Records[0].SuccessorLegacyID = "OR-0" + strconv.Itoa(bundle.Records[1].Number)
	plan, err := PlanImport(fixture.root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(fixture.root, plan); err != nil {
		t.Fatal(err)
	}
	successorID := CanonicalImportID(bundle.Source.System, bundle.Records[1], importRoleRecord, bundle.Records[1].CreatedAt)
	_, lifecycle, err := Project(fixture.root, fixture.root.Base(), plan.records[0].message.Header.ID)
	if err != nil || lifecycle.SuccessorID != successorID {
		t.Fatalf("successor projection = %#v, %v", lifecycle, err)
	}
	replay := bundle
	replay.Records = append([]ImportRecord(nil), bundle.Records...)
	replay.Records[0].LegacyID = "OR-0" + strconv.Itoa(replay.Records[0].Number)
	replay.Records[0].SuccessorLegacyID = testImportLegacyID(replay.Records[1].Number)
	replay.Records[1].LegacyID = "OR-0" + strconv.Itoa(replay.Records[1].Number)
	second, err := PlanImport(fixture.root, replay)
	if err != nil || second.Created != 0 || second.Skipped != 2 {
		t.Fatalf("re-spelled successor replay = %#v, %v", second, err)
	}
}

func TestImportORRejectsMismatchedAliasNumber(t *testing.T) {
	fixture := newImportFixture(t)
	mismatch := testImportBundle(t)
	mismatch.Records = mismatch.Records[:1]
	mismatch.Records[0].LegacyID = testImportLegacyID(9002)
	if _, err := PlanImport(fixture.root, mismatch); err == nil || !strings.Contains(err.Error(), "disagree") {
		t.Fatalf("mismatched alias number error = %v", err)
	}
	selfSuccessor := testImportBundle(t)
	selfSuccessor.Records = selfSuccessor.Records[:1]
	selfSuccessor.Records[0].State = StateSuperseded
	selfSuccessor.Records[0].SuccessorLegacyID = "OR-0" + strconv.Itoa(selfSuccessor.Records[0].Number)
	if _, err := PlanImport(fixture.root, selfSuccessor); err == nil || !strings.Contains(err.Error(), "cannot supersede itself") {
		t.Fatalf("self-supersession error = %v", err)
	}
	wrongKind := testImportBundle(t)
	wrongKind.Records = wrongKind.Records[:1]
	wrongKind.Records[0].LegacyID = "N" + strconv.Itoa(wrongKind.Records[0].Number)
	if _, err := PlanImport(fixture.root, wrongKind); err == nil || !strings.Contains(err.Error(), "disagree") {
		t.Fatalf("question alias in owner-record bundle error = %v", err)
	}
}

func importFileList(t *testing.T, root string) string {
	t.Helper()
	var files []string
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			files = append(files, path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return strings.Join(files, "\n")
}
