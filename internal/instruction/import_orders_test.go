package instruction

import (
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
	if err := writeStandingOrderImportMessage(fixture.root, dir, record.withdrawal.Header.ID, record.withdrawalData); err != nil {
		t.Fatal(err)
	}
	// Review finding: a partial fresh closed write sent a withdrawal notice after a delayed resume or rerun.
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
	replayed, err := PlanImportAt(fixture.root, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if replayed.Records[0].noticeAction != "" {
		t.Fatalf("fresh closed rerun notice = %q", replayed.Records[0].noticeAction)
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
	plan, err := PlanImportAt(fixture.root, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if plan.Records[0].noticeAction != "" || plan.Records[1].noticeAction != "add" {
		t.Fatalf("replacement notices = %q, %q", plan.Records[0].noticeAction, plan.Records[1].noticeAction)
	}
	provenance, ok := plan.Records[0].withdrawal.Header.Context[StandingOrderImportContext].(map[string]any)
	if !ok || provenance["source"] != bundle.Source.System || provenance["bundle_digest"] != importBundleDigest(bundle) {
		t.Fatalf("withdrawal import provenance = %#v", plan.Records[0].withdrawal.Header.Context)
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
	if !slices.Equal(message.Labels, []string{"standing-order"}) || message.Context["order_audience_role"] != "lead" {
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
