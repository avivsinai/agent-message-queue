package requests

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

// TestSweepAndCompactionOrderByParsedTime is agent-message-queue-y5ym: the
// sweep and the compaction list must order oldest write first by the parsed
// UpdatedAt time, not by its text. protocol.FormatTime is RFC3339Nano, which
// drops trailing zeros, so "10:00:00.1Z" sorts after "10:00:00.15Z" as text
// ("Z" > a digit) although it is earlier. Both lists must return the earlier
// record first, with the request ref as the tie-break.
func TestSweepAndCompactionOrderByParsedTime(t *testing.T) {
	// earlier is the older write; text order would place it after later.
	earlier := newRecord("11111111-1111-4111-8111-0000000000a1")
	later := newRecord("11111111-1111-4111-8111-0000000000a2")
	earlier.UpdatedAt = "2026-09-08T10:00:00.1Z"
	later.UpdatedAt = "2026-09-08T10:00:00.15Z"

	write := func(t *testing.T, dir string, rec *Record) {
		t.Helper()
		recDir := filepath.Join(dir, layoutVersion, requestsDir, rec.CreatorHost)
		if err := os.MkdirAll(recDir, dirMode); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		name := rec.TargetID + "__" + rec.RequestID + recordSuffix
		if err := os.WriteFile(filepath.Join(recDir, name), data, fileMode); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("ListSweep", func(t *testing.T) {
		dir := t.TempDir()
		// Non-terminal records owe sweep work.
		for _, rec := range []*Record{earlier, later} {
			r := *rec
			r.State = protocol.StateDispatching
			write(t, dir, &r)
		}
		s, err := Open(dir, withClock(fixedClock))
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		defer func() { _ = s.Close() }()
		got := s.ListSweep()
		if len(got) != 2 {
			t.Fatalf("sweep returned %d records, want 2", len(got))
		}
		if got[0].RequestID != earlier.RequestID || got[1].RequestID != later.RequestID {
			t.Fatalf("sweep order = [%s %s], want oldest first [%s %s]",
				got[0].RequestID, got[1].RequestID, earlier.RequestID, later.RequestID)
		}
	})

	t.Run("CompactionCandidates", func(t *testing.T) {
		dir := t.TempDir()
		// Terminal, non-tombstone records are compaction candidates.
		for _, rec := range []*Record{earlier, later} {
			r := *rec
			r.State = protocol.StateCompleted
			r.Result = &protocol.Result{Text: "done"}
			r.AckDigest = protocol.EvidenceDigest(r.Result)
			r.Acknowledged = true
			write(t, dir, &r)
		}
		s, err := Open(dir, withClock(fixedClock))
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		defer func() { _ = s.Close() }()
		got := s.CompactionCandidates()
		if len(got) != 2 {
			t.Fatalf("compaction returned %d keys, want 2", len(got))
		}
		if got[0].RequestID != earlier.RequestID || got[1].RequestID != later.RequestID {
			t.Fatalf("compaction order = [%s %s], want oldest first [%s %s]",
				got[0].RequestID, got[1].RequestID, earlier.RequestID, later.RequestID)
		}
	})
}
