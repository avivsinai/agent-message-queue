package instruction

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestStandingOrderImportChainedReplacementKeepsStoredFacts(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testStandingOrderBundle()
	previous := bundle.Records[0]
	previous.State, previous.SuccessorLegacyID, previous.ClosedAt = "replaced", "S8", "2026-01-02T00:00:00Z"
	successor := bundle.Records[0]
	successor.LegacyID, successor.Number = "S8", 8
	successor.Words = "Keep every diff and its tests."
	bundle.Records = []ImportRecord{previous, successor}
	first, err := PlanImportAt(fixture.root, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(fixture.root, first); err != nil {
		t.Fatal(err)
	}

	next := bundle
	next.Source.Snapshot = "source-2"
	next.Records = append([]ImportRecord(nil), bundle.Records...)
	next.Records[1].State = "replaced"
	next.Records[1].SuccessorLegacyID = "S9"
	next.Records[1].ClosedAt = "2026-01-02T01:00:00Z"
	last := successor
	last.LegacyID, last.Number, last.CreatedAt = "S9", 9, "2026-01-02T01:00:00Z"
	last.Words = "Keep every diff, its tests, and its review."
	next.Records = append(next.Records, last)
	// Review finding: a chained replacement changed S8's stored refs when S8 left active state, blocking every later snapshot.
	second, err := PlanImportAt(fixture.root, next, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(fixture.root, second); err != nil {
		t.Fatal(err)
	}
	replay, err := PlanImportAt(fixture.root, next, time.Now().UTC())
	if err != nil || replay.Created != 0 || replay.Skipped != 3 {
		t.Fatalf("chained replacement replay = %#v, %v", replay, err)
	}
}

func TestStandingOrderImportSourceOnlyPredecessorReplays(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testStandingOrderBundle()
	previous := bundle.Records[0]
	previous.Gate = "synthetic.gate"
	previous.State, previous.SuccessorLegacyID, previous.ClosedAt = "replaced", "S8", "2026-01-02T00:00:00Z"
	successor := bundle.Records[0]
	successor.LegacyID, successor.Number = "S8", 8
	bundle.Records = []ImportRecord{previous, successor}
	first, err := PlanImportAt(fixture.root, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	// Review finding: a successor referenced a source-only predecessor ID derived from the run time, so replay conflicted and named a missing record.
	if refs := first.Records[1].message.Header.Refs; len(refs) != 0 {
		t.Fatalf("successor references source-only predecessor: %#v", refs)
	}
	if err := CommitImport(fixture.root, first); err != nil {
		t.Fatal(err)
	}
	replay, err := PlanImportAt(fixture.root, bundle, time.Now().Add(time.Second).UTC())
	if err != nil || replay.Created != 0 || replay.Skipped != 1 || replay.SourceOnly != 1 {
		t.Fatalf("source-only predecessor replay = %#v, %v", replay, err)
	}
}

func TestStandingOrderImportOverlappingCommitRefusesSecondIdentity(t *testing.T) {
	for _, test := range []struct {
		name        string
		state       string
		closedAt    string
		withdrawals int
	}{
		{name: "active order", state: "active"},
		{name: "withdrawal only", state: "withdrawn", closedAt: "2026-01-02T00:00:00Z", withdrawals: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newImportFixture(t)
			other := reopenImportRoot(t, fixture.root.Base())
			bundle := testStandingOrderBundle()
			bundle.Records[0].State = test.state
			bundle.Records[0].ClosedAt = test.closedAt
			stamp := time.Now().UTC().Truncate(time.Millisecond)
			first, err := PlanImportAt(fixture.root, bundle, stamp)
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(2 * time.Millisecond) // Distinct ID times model two overlapping runs.
			second, err := PlanImportAt(other, bundle, stamp.Add(time.Millisecond))
			if err != nil {
				t.Fatal(err)
			}
			if first.Records[0].CanonicalID == second.Records[0].CanonicalID {
				t.Fatal("overlapping plans shared one ID time")
			}
			if err := CommitImport(fixture.root, first); err != nil {
				t.Fatal(err)
			}
			// Review finding: overlapping imports committed two IDs for one stable order identity.
			if err := CommitImport(other, second); !errors.Is(err, ErrImportConflict) {
				t.Fatalf("second overlapping commit = %v, want ErrImportConflict", err)
			}
			state, err := readStandingOrderImportState(fixture.root)
			if err != nil {
				t.Fatal(err)
			}
			if len(state.raw) != 1 || len(state.withdrawalRaw) != test.withdrawals || state.raw[first.Records[0].CanonicalID] == nil {
				t.Fatalf("overlapping commit files = %d orders, %d withdrawals", len(state.raw), len(state.withdrawalRaw))
			}
		})
	}
}

func TestStandingOrderImportSuccessorFirstResumesPredecessorIdentity(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testStandingOrderBundle()
	previous := bundle.Records[0]
	previous.State, previous.SuccessorLegacyID, previous.ClosedAt = "replaced", "S8", "2026-01-02T00:00:00Z"
	successor := bundle.Records[0]
	successor.LegacyID, successor.Number = "S8", 8
	successor.Words = "Keep every diff and its tests."
	bundle.Records = []ImportRecord{successor, previous}
	first, err := PlanImportAt(fixture.root, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	if err := writeStandingOrderImportMessage(fixture.root, dir, first.Records[0].CanonicalID, first.Records[0].data); err != nil {
		t.Fatal(err)
	}
	// Review finding: a successor written before its predecessor lost the predecessor's import ID on resume.
	resumed, err := PlanImportAt(fixture.root, bundle, time.Now().Add(time.Second).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(fixture.root, resumed); err != nil {
		t.Fatal(err)
	}
}

func TestStandingOrderImportCrashCannotLeaveClosedOrderActive(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testStandingOrderBundle()
	bundle.Records[0].State = "withdrawn"
	bundle.Records[0].ClosedAt = "2026-01-02T00:00:00Z"
	plan, err := PlanImportAt(fixture.root, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	crash := errors.New("synthetic crash")
	standingOrderImportBetweenWritesForTest = func() error { return crash }
	t.Cleanup(func() { standingOrderImportBetweenWritesForTest = nil })
	// Review finding: a crash after the canonical write but before its withdrawal left a closed order active.
	if err := CommitImport(fixture.root, plan); !errors.Is(err, crash) {
		t.Fatalf("commit crash = %v", err)
	}
	if _, lifecycle, err := Project(fixture.root, "", plan.Records[0].CanonicalID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("partial closed order projected as %#v, %v", lifecycle, err)
	}
	standingOrderImportBetweenWritesForTest = nil
	resumed, err := PlanImportAt(fixture.root, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(fixture.root, resumed); err != nil {
		t.Fatal(err)
	}
	if _, lifecycle, err := Project(fixture.root, "", plan.Records[0].CanonicalID); err != nil || lifecycle.State != StateWithdrawn {
		t.Fatalf("resumed closed order = %#v, %v", lifecycle, err)
	}
}

func TestStandingOrderNoticeTimestampReturnsParseError(t *testing.T) {
	// Review finding: notice planning discarded an invalid ID timestamp and returned a zero time without an error.
	if _, err := (ImportPlanRecord{noticeStamp: "not-a-time"}).NoticeTimestamp(); err == nil {
		t.Fatal("invalid notice timestamp returned no error")
	}
}

func TestStandingOrderImportHasNativeOwnerAuthorityAndProvenance(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testStandingOrderBundle()
	plan, err := PlanImportAt(fixture.root, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	provenance, ok := plan.Records[0].message.Header.Context[StandingOrderImportContext].(map[string]any)
	if !ok {
		t.Fatalf("owner import provenance = %#v", plan.Records[0].message.Header.Context)
	}
	encoded, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	// Review finding: imported orders lacked owner-import provenance even though the explicit digest-checked import grants native owner authority.
	if provenance["source"] != bundle.Source.System || provenance["bundle_digest"] != Digest(string(encoded)) {
		t.Fatalf("owner import provenance = %#v", provenance)
	}
	if err := CommitImport(fixture.root, plan); err != nil {
		t.Fatal(err)
	}
	record, lifecycle, err := Project(fixture.root, "", plan.Records[0].CanonicalID)
	if err != nil || record.Import != nil || lifecycle.State != StateOpen {
		t.Fatalf("native imported order = %#v, %#v, %v", record, lifecycle, err)
	}
}
