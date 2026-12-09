package notificationattempt

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// agent-message-queue-qjtz: RFC3339Nano omits trailing zeros, so its raw
// string order is not time order; map iteration also reversed timestamp ties.
func TestListUsesChronologyAndJournalOrderForTimestamps(t *testing.T) {
	root := t.TempDir()
	writer := NewWriter(root, "codex")
	ids := []string{"z-earliest", "a-next", "z-tied", "a-tied"}
	stamps := []string{
		"2026-12-09T04:29:00Z",
		"2026-12-09T04:29:00.5Z",
		"2026-12-09T04:29:00.501Z",
		"2026-12-09T04:29:00.501Z",
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = handle.Close() })
	for i, id := range ids {
		if err := writer.append(Record{
			Schema: SchemaVersion, AttemptID: id, Phase: PhasePrepared,
			MessageIDs: []string{"pending"}, Agent: "codex", Mode: "raw", RecordedAt: stamps[i],
		}); err != nil {
			t.Fatal(err)
		}
	}
	for n := 0; n < 100; n++ {
		attempts, err := ListDeliveryRoot(handle, "codex", "pending")
		if err != nil {
			t.Fatal(err)
		}
		for i, got := range attempts {
			if got.Prepared.AttemptID != ids[i] {
				t.Fatalf("pass %d attempt %d = %q, want journal-chronology id %q", n, i, got.Prepared.AttemptID, ids[i])
			}
		}
	}
}

func TestCompactUsesTimestampChronologyWithinOneAttempt(t *testing.T) {
	records := []Record{
		{Schema: SchemaVersion, Phase: PhasePrepared, RecordedAt: "2026-12-09T04:29:00.5Z"},
		{Schema: SchemaVersion, Phase: PhaseResult, RecordedAt: "2026-12-09T04:29:00.501Z"},
	}
	compacted, err := compactAttempt("one", records)
	if err != nil {
		t.Fatal(err)
	}
	if compacted.latestTime != records[1].RecordedAt {
		t.Fatalf("latest compacted timestamp = %q, want %q", compacted.latestTime, records[1].RecordedAt)
	}
}
