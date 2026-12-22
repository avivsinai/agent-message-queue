package instruction

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Regression for the board-pruned import failure: an older board released a
// withdrawn imported order and its withdrawal while the S7 alias survived.
// The replay must restore the pair under the alias target, keep S7 stable,
// and stay idempotent instead of failing the reservation with
// collision: duplicate_number: standing_order 7.
func TestStandingOrderImportRestoresLegacyPrunedPair(t *testing.T) {
	raw := `{"source":"synthetic"}`
	bundle := ImportBundle{
		Schema: ImportSchemaV2,
		Source: ImportSource{System: "example", Snapshot: "source-1", ExportedAt: "2026-01-02T03:04:05Z"},
		Records: []ImportRecord{{
			Kind: ImportKindStandingOrder, LegacyID: "S7", Number: 7,
			CreatedAt: "2026-01-01T00:00:00Z", RecordKind: "standing_order",
			State: "withdrawn", ClosedAt: "2026-01-02T00:00:00Z", Words: "Keep every diff tested.",
			Scope: "role:lead", SourceRecord: raw, SourceRecordSHA256: func() string { sum := sha256.Sum256([]byte(raw)); return hex.EncodeToString(sum[:]) }(),
		}},
	}
	root := newImportFixture(t).root
	digest := importBundleDigest(bundle)
	reservedAt := time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)
	plan, err := PlanImportAt(root, bundle, reservedAt)
	if err != nil {
		t.Fatalf("first PlanImportAt: %v", err)
	}
	if len(plan.Records) != 1 || plan.Records[0].CanonicalID == "" || plan.Records[0].WithdrawalID == "" {
		t.Fatalf("unexpected first plan: %+v", plan.Records)
	}
	originalOrderID := plan.Records[0].CanonicalID
	originalWithdrawalID := plan.Records[0].WithdrawalID
	if err := CommitImport(root, plan); err != nil {
		t.Fatalf("first CommitImport: %v", err)
	}
	assignments, err := ImportAssignments(plan)
	if err != nil {
		t.Fatalf("first ImportAssignments: %v", err)
	}
	if err := displayid.Reserve(root, digest, assignments, ImportObservedMaxima(plan), reservedAt); err != nil {
		t.Fatalf("first Reserve: %v", err)
	}
	if err := displayid.ImportBatch(root, digest, assignments, ImportObservedMaxima(plan)); err != nil {
		t.Fatalf("first ImportBatch: %v", err)
	}

	// Apply the unchanged legacy prune hold-set outcome: the imported order
	// and its withdrawal are released while the alias and one unrelated
	// native decision survive.
	sentDir := fsq.MailboxRootRelativePath("user", fsq.MailboxOutboxSent)
	for _, id := range []string{originalOrderID, originalWithdrawalID} {
		if err := root.Remove(sentDir + "/" + id + ".md"); err != nil {
			t.Fatalf("prune %s: %v", id, err)
		}
	}
	native := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: "20260101T000000000000Z_native", From: "user", To: []string{"user"},
		Thread: "standing-orders", Created: "2026-01-01T00:00:00Z", Notify: format.NotifyPassive,
		Priority: format.PriorityNormal, Kind: format.KindDecision, Labels: []string{"standing-order"},
	}, Body: "Native order."}
	nativeData, err := native.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFileWholeExclusive(sentDir, native.Header.ID+".md", nativeData, 0o600); err != nil {
		t.Fatal(err)
	}

	replayStamp := reservedAt.Add(2 * time.Hour)
	replay, err := PlanImportAt(root, bundle, replayStamp)
	if err != nil {
		t.Fatalf("replay PlanImportAt: %v", err)
	}
	if got := replay.Records[0].CanonicalID; got != originalOrderID {
		t.Errorf("replay must reuse the alias target %s, got %s", originalOrderID, got)
	}
	if got := replay.Records[0].WithdrawalID; got != originalWithdrawalID {
		t.Errorf("replay must reuse the withdrawal identity %s, got %s", originalWithdrawalID, got)
	}
	if !replay.Records[0].Write {
		t.Errorf("replay must restore the pruned pair, plan: %+v", replay.Records[0])
	}
	replayAssignments, err := ImportAssignments(replay)
	if err != nil {
		t.Fatalf("replay ImportAssignments: %v", err)
	}
	if len(replayAssignments) != 1 || replayAssignments[0].Target.ID != originalOrderID {
		t.Fatalf("replay assignment must target the alias identity: %+v", replayAssignments)
	}
	if err := displayid.Reserve(root, digest, replayAssignments, ImportObservedMaxima(replay), replayStamp); err != nil {
		t.Fatalf("replay Reserve must not collide: %v", err)
	}
	if err := CommitImport(root, replay); err != nil {
		t.Fatalf("replay CommitImport: %v", err)
	}
	if err := displayid.ImportBatch(root, digest, replayAssignments, ImportObservedMaxima(replay)); err != nil {
		t.Fatalf("replay ImportBatch: %v", err)
	}

	// The restored withdrawal is published before its order; the pair is
	// durable and the order is not readable as active.
	state, err := readStandingOrderImportState(root)
	if err != nil {
		t.Fatalf("read restored state: %v", err)
	}
	if !state.withdrawn[originalOrderID] {
		t.Errorf("restored order %s must be withdrawn", originalOrderID)
	}
	if _, ok := state.raw[originalOrderID]; !ok {
		t.Errorf("restored order %s missing from the owner sent mailbox", originalOrderID)
	}
	if _, ok := state.withdrawalRaw[originalWithdrawalID]; !ok {
		t.Errorf("restored withdrawal %s missing from the owner sent mailbox", originalWithdrawalID)
	}

	index, err := displayid.Load(root)
	if err != nil {
		t.Fatalf("load aliases: %v", err)
	}
	target, err := index.Resolve(displayid.KindStandingOrder, "S7")
	if err != nil {
		t.Fatalf("resolve S7: %v", err)
	}
	if target.ID != originalOrderID {
		t.Errorf("S7 must stay stable at %s, got %s", originalOrderID, target.ID)
	}

	// A third replay of the same bundle writes nothing and reserves cleanly.
	thirdStamp := replayStamp.Add(2 * time.Hour)
	third, err := PlanImportAt(root, bundle, thirdStamp)
	if err != nil {
		t.Fatalf("third PlanImportAt: %v", err)
	}
	if third.Records[0].Write {
		t.Errorf("third replay must be idempotent, plan: %+v", third.Records[0])
	}
	thirdAssignments, err := ImportAssignments(third)
	if err != nil {
		t.Fatalf("third ImportAssignments: %v", err)
	}
	if err := displayid.Reserve(root, digest, thirdAssignments, ImportObservedMaxima(third), thirdStamp); err != nil {
		t.Fatalf("third Reserve: %v", err)
	}
	if err := CommitImport(root, third); err != nil {
		t.Fatalf("third CommitImport: %v", err)
	}
	if err := displayid.ImportBatch(root, digest, thirdAssignments, ImportObservedMaxima(third)); err != nil {
		t.Fatalf("third ImportBatch: %v", err)
	}
}

// The recovery must not rebind an alias to an unrelated import identity or
// hide a real numbering collision.
func TestStandingOrderImportAliasRecoveryRefusesDifferentSuffix(t *testing.T) {
	root := newImportFixture(t).root
	aliasTarget := displayid.Target{Root: "base", ID: "20260101T000000000000Z_import_0123456789abcdef"}
	otherTarget := displayid.Target{Root: "base", ID: "20260102T000000000000Z_import_fedcba9876543210"}
	plainTarget := displayid.Target{Root: "base", ID: "20260101T000000000000Z_native"}
	digest := strings.Repeat("a", 64)
	reservedAt := time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)
	seed := []displayid.Assignment{{Kind: displayid.KindStandingOrder, Number: 7, Target: aliasTarget}}
	if err := displayid.Reserve(root, digest, seed, map[displayid.Kind]uint64{}, reservedAt); err != nil {
		t.Fatalf("seed Reserve: %v", err)
	}
	if err := displayid.ImportBatch(root, digest, seed, map[displayid.Kind]uint64{}); err != nil {
		t.Fatalf("seed ImportBatch: %v", err)
	}
	for name, target := range map[string]displayid.Target{"different_suffix": otherTarget, "native_target": plainTarget} {
		t.Run(name, func(t *testing.T) {
			assignments := []displayid.Assignment{{Kind: displayid.KindStandingOrder, Number: 7, Target: target}}
			err := displayid.Reserve(root, strings.Repeat("b", 64), assignments, map[displayid.Kind]uint64{}, reservedAt.Add(time.Hour))
			if err == nil || !strings.Contains(err.Error(), "duplicate_number") {
				t.Fatalf("Reserve with a different identity must refuse duplicate_number, got %v", err)
			}
		})
	}
}
