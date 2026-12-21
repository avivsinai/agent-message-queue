package instruction

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func testStandingOrderBundle() ImportBundle {
	raw := `{"source":"synthetic"}`
	return ImportBundle{
		Schema: ImportSchemaV2,
		Source: ImportSource{System: "example", Snapshot: "source-1", ExportedAt: "2026-01-02T03:04:05Z"},
		Records: []ImportRecord{{
			Kind: ImportKindStandingOrder, LegacyID: "S7", Number: 7,
			CreatedAt: "2026-01-01T00:00:00Z", RecordKind: TypeStandingOrder, State: "active",
			Words: "Keep every diff tested.", Scope: "role:lead",
			SourceRecord: raw, SourceRecordSHA256: Digest(raw),
		}},
	}
}

func TestStandingOrderImportLaterSnapshotWithdrawsEarlierActivation(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testStandingOrderBundle()
	plan, err := PlanImport(fixture.root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(fixture.root, plan); err != nil {
		t.Fatal(err)
	}
	canonicalID := plan.Records[0].CanonicalID
	_, lifecycle, err := Project(fixture.root, "", canonicalID)
	if err != nil || lifecycle.State != StateOpen {
		t.Fatalf("active lifecycle = %#v, %v", lifecycle, err)
	}
	replay, err := PlanImport(fixture.root, bundle)
	if err != nil || replay.Created != 0 || replay.Skipped != 1 {
		t.Fatalf("active replay = %#v, %v", replay, err)
	}

	closed := bundle
	closed.Source.Snapshot = "source-2"
	closed.Records = append([]ImportRecord(nil), bundle.Records...)
	closed.Records[0].State = "withdrawn"
	closed.Records[0].ClosedAt = "2026-01-02T00:00:00Z"
	// Lifecycle changes alter opaque source metadata, not native message identity.
	closed.Records[0].SourceRecord = `{"source":"synthetic","state":"withdrawn"}`
	closed.Records[0].SourceRecordSHA256 = Digest(closed.Records[0].SourceRecord)
	withdrawalPlan, err := PlanImport(fixture.root, closed)
	if err != nil {
		t.Fatal(err)
	}
	if !withdrawalPlan.Records[0].Write || withdrawalPlan.Records[0].noticeAction != "withdraw" || withdrawalPlan.Records[0].WithdrawalID == "" {
		t.Fatalf("withdrawal plan = %#v", withdrawalPlan.Records[0])
	}
	if err := CommitImport(fixture.root, withdrawalPlan); err != nil {
		t.Fatal(err)
	}
	_, lifecycle, err = Project(fixture.root, "", canonicalID)
	if err != nil || lifecycle.State != StateWithdrawn {
		t.Fatalf("withdrawn lifecycle = %#v, %v", lifecycle, err)
	}
	withdrawnReplay, err := PlanImport(fixture.root, closed)
	if err != nil || withdrawnReplay.Created != 0 || withdrawnReplay.Skipped != 1 || withdrawnReplay.Records[0].noticeAction != "withdraw" {
		t.Fatalf("withdrawn replay = %#v, %v", withdrawnReplay, err)
	}

	fresh := newImportFixture(t)
	freshPlan, err := PlanImport(fresh.root, closed)
	if err != nil {
		t.Fatal(err)
	}
	if freshPlan.Records[0].noticeAction != "" {
		t.Fatalf("fresh closed history plans a notice: %#v", freshPlan.Records[0])
	}
	if err := CommitImport(fresh.root, freshPlan); err != nil {
		t.Fatal(err)
	}
	_, lifecycle, err = Project(fresh.root, "", freshPlan.Records[0].CanonicalID)
	if err != nil || lifecycle.State != StateWithdrawn {
		t.Fatalf("fresh closed lifecycle = %#v, %v", lifecycle, err)
	}
}

func TestStandingOrderImportFreshClosedCrashStaysSilent(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testStandingOrderBundle()
	bundle.Records[0].State = "withdrawn"
	bundle.Records[0].ClosedAt = "2026-01-02T00:00:00Z"
	reservedAt := time.Now().Add(-10 * time.Minute).UTC()
	plan, err := PlanImportAt(fixture.root, bundle, reservedAt)
	if err != nil {
		t.Fatal(err)
	}
	record := plan.Records[0]
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	if err := writeStandingOrderImportMessage(fixture.root, dir, record.message.Header.ID, record.data); err != nil {
		t.Fatal(err)
	}
	// Review finding: the standing-order import review found that a partial fresh closed write sent a withdrawal notice after a delayed resume or rerun.
	resumed, err := PlanImportAt(fixture.root, bundle, reservedAt)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Records[0].noticeAction != "" {
		t.Fatalf("fresh closed resume notice = %q", resumed.Records[0].noticeAction)
	}
	if err := CommitImport(fixture.root, resumed); err != nil {
		t.Fatal(err)
	}
	replayed, err := PlanImport(fixture.root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if replayed.Records[0].noticeAction != "" {
		t.Fatalf("fresh closed rerun notice = %q", replayed.Records[0].noticeAction)
	}
}

func TestStandingOrderImportSourceOnlyRecordsHaveNoLiveEffect(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testStandingOrderBundle()
	gate := bundle.Records[0]
	gate.Gate = "synthetic.gate"
	project := gate
	project.LegacyID, project.Number, project.Scope, project.Gate = "S8", 8, "project:example", ""
	bundle.Records = []ImportRecord{gate, project}
	plan, err := PlanImport(fixture.root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Created != 0 || plan.Skipped != 0 || plan.SourceOnly != 2 {
		t.Fatalf("source-only counts = %#v", plan)
	}
	for _, record := range plan.Records {
		if record.Disposition != "source_only" || record.Write || record.CanonicalID != "" || record.noticeAction != "" {
			t.Fatalf("source-only record = %#v", record)
		}
	}
	if err := CommitImport(fixture.root, plan); err != nil {
		t.Fatal(err)
	}
	assignments, err := ImportAssignments(plan)
	if err != nil || len(assignments) != 0 {
		t.Fatalf("source-only assignments = %#v, %v", assignments, err)
	}
	state, err := readStandingOrderImportState(fixture.root)
	if err != nil || len(state.raw) != 0 || len(state.withdrawalRaw) != 0 {
		t.Fatalf("source-only writes = %#v, %v", state, err)
	}
}

func TestStandingOrderImportReplacementActivatesOnlySuccessor(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testStandingOrderBundle()
	previous := bundle.Records[0]
	previous.State, previous.SuccessorLegacyID, previous.ClosedAt = "replaced", "S8", "2026-01-02T00:00:00Z"
	successor := bundle.Records[0]
	successor.LegacyID, successor.Number, successor.CreatedAt = "S8", 8, "2026-01-02T00:00:00Z"
	successor.Words = "Keep every diff and its tests."
	bundle.Records = []ImportRecord{previous, successor}
	plan, err := PlanImport(fixture.root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Records[0].noticeAction != "" || plan.Records[1].noticeAction != "add" {
		t.Fatalf("replacement notices = %q, %q", plan.Records[0].noticeAction, plan.Records[1].noticeAction)
	}
	if err := CommitImport(fixture.root, plan); err != nil {
		t.Fatal(err)
	}
	_, oldLifecycle, err := Project(fixture.root, "", plan.Records[0].CanonicalID)
	if err != nil || oldLifecycle.State != StateWithdrawn {
		t.Fatalf("replaced lifecycle = %#v, %v", oldLifecycle, err)
	}
	_, newLifecycle, err := Project(fixture.root, "", plan.Records[1].CanonicalID)
	if err != nil || newLifecycle.State != StateOpen || newLifecycle.SuccessorID != "" {
		t.Fatalf("successor lifecycle = %#v, %v", newLifecycle, err)
	}
	stored, err := Lookup(fixture.root, "", plan.Records[1].CanonicalID)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := LookupSentEntry(fixture.root, "", stored.MessageID)
	if err != nil || len(entry.Refs) != 1 || entry.Refs[0] != plan.Records[0].CanonicalID {
		t.Fatalf("successor refs = %#v, %v", entry.Refs, err)
	}
}

func TestStandingOrderImportRejectsDanglingReplacement(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testStandingOrderBundle()
	bundle.Records[0].State = "replaced"
	bundle.Records[0].SuccessorLegacyID = "S99"
	bundle.Records[0].ClosedAt = "2026-01-02T00:00:00Z"
	if _, err := PlanImport(fixture.root, bundle); err == nil || !strings.Contains(err.Error(), "must name a standing order in the same bundle") {
		t.Fatalf("dangling replacement error = %v", err)
	}
}

func TestStandingOrderImportChangedFactsConflict(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testStandingOrderBundle()
	plan, err := PlanImport(fixture.root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(fixture.root, plan); err != nil {
		t.Fatal(err)
	}
	changed := bundle
	changed.Records = append([]ImportRecord(nil), bundle.Records...)
	changed.Records[0].Words = "Different words."
	if _, err := PlanImport(fixture.root, changed); !errors.Is(err, ErrImportConflict) {
		t.Fatalf("changed-facts error = %v", err)
	}
	entry, err := LookupSentEntry(fixture.root, "", plan.Records[0].CanonicalID)
	if err != nil || entry.Body != "Keep every diff tested.\n" {
		t.Fatalf("stored order changed: %#v, %v", entry, err)
	}
}

func TestPlanImportStandingOrderUsesNativeOrderShape(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testStandingOrderBundle()
	importStamp := time.Now().UTC()
	plan, err := PlanImportAt(fixture.root, bundle, importStamp)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Created != 1 || plan.Skipped != 0 || len(plan.Records) != 1 {
		t.Fatalf("plan = %#v", plan)
	}
	record := plan.Records[0]
	message := record.message.Header
	if !strings.HasSuffix(message.ID, importSuffix(bundle.Source.System, bundle.Records[0], importRoleRecord)) ||
		message.From != thread.HumanHandle || !slices.Equal(message.To, []string{thread.HumanHandle}) ||
		message.Thread != "standing-orders" || message.Kind != format.KindDecision || message.Notify != format.NotifyPassive || message.Priority != format.PriorityNormal {
		t.Fatalf("native order header = %#v", message)
	}
	if !slices.Equal(message.Labels, []string{"standing-order"}) || len(message.Context) != 1 || message.Context["order_audience_role"] != "lead" {
		t.Fatalf("native labels/context = %#v / %#v", message.Labels, message.Context)
	}
	if _, found := message.Context["standing_order"]; found {
		t.Fatalf("new persisted standing_order context: %#v", message.Context)
	}
	if record.Scope != "role:lead" || record.Disposition != "active" {
		t.Fatalf("result fields = %#v", record)
	}
	assignments, err := ImportAssignments(plan)
	if err != nil {
		t.Fatal(err)
	}
	want := displayid.Assignment{Kind: displayid.KindStandingOrder, Number: 7, Target: displayid.Target{Root: "base", ID: message.ID}}
	if len(assignments) != 1 || assignments[0] != want {
		t.Fatalf("assignments = %#v, want %#v", assignments, want)
	}
}
