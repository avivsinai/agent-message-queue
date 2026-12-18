package displayid

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// Maintainer review: a counter at its top value must not move an existing alias.
func TestBackfillRefusesCounterAtExistingMaximum(t *testing.T) {
	root := writerRoot(t)
	firstAlias := fmt.Sprintf("OR-%04d", 1)
	maximumAlias := fmt.Sprintf("OR-%d", ^uint64(0))
	document := fmt.Sprintf(`{"schema":1,"next":{"owner_record":1,"standing_order":1},"aliases":{"owner_record":{%q:{"root":"base","id":"old-one"},%q:{"root":"base","id":"maximum"}}}}`, firstAlias, maximumAlias)
	writeWriterDocument(t, root, document)
	records := []BackfillRecord{
		{Kind: KindOwnerRecord, Target: Target{Root: "base", ID: "old-one"}, Created: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
		{Kind: KindOwnerRecord, Target: Target{Root: "base", ID: "new-one"}, Created: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)},
	}
	snapshot := func() ([]BackfillRecord, error) { return records, nil }
	if _, err := Backfill(root, "", snapshot, nil); ErrorReason(err) != "invalid_counter" {
		t.Fatalf("maximum-counter backfill = %v", err)
	}
	index, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if alias, found := index.Lookup(KindOwnerRecord, Target{Root: "base", ID: "old-one"}); !found || alias != firstAlias {
		t.Fatalf("existing alias moved to %q, found=%v", alias, found)
	}
}

func TestBackfillDryRunChecksSidecarSize(t *testing.T) {
	root := writerRoot(t)
	prefix, suffix := `{"schema":1,"aliases":{},"future":"`, `"}`
	padding := MaxSidecarSize - 1 - len(prefix) - len(suffix)
	data := prefix + strings.Repeat("x", padding) + suffix
	if len(data) != MaxSidecarSize-1 {
		t.Fatalf("fixture size = %d", len(data))
	}
	writeWriterDocument(t, root, data)
	if _, err := Load(root); err != nil {
		t.Fatalf("fixture is not reader-valid: %v", err)
	}
	snapshot := func() ([]BackfillRecord, error) {
		return []BackfillRecord{{Kind: KindOwnerRecord, Target: Target{Root: "base", ID: testMessageID}, Created: time.Now().UTC()}}, nil
	}
	if _, err := Backfill(root, "", snapshot, nil); ErrorReason(err) != "too_large" {
		t.Fatalf("oversized dry-run = %v", err)
	}
}

// PR review: changed history must never force a full snapshot under the alias lock.
func TestBackfillChangedHistoryRefusesWithoutLockedRescan(t *testing.T) {
	root := writerRoot(t)
	writeWriterDocument(t, root, `{"schema":1,"aliases":{}}`)
	existing := Target{Root: "base", ID: testMessageID}
	concurrent := Target{Root: "base", ID: testMessageID + "-concurrent"}
	calls := 0
	done := make(chan error, 1)
	snapshot := func() ([]BackfillRecord, error) {
		calls++
		if calls == 3 {
			release, acquired, err := lock.TryExclusive(filepath.Join(root.Base(), SidecarLockPath))
			if err != nil || !acquired {
				t.Fatalf("changed-history rescan held the alias lock: %v, acquired=%v", err, acquired)
			}
			release()
			go func() {
				_, err := Allocate(root, KindOwnerRecord, concurrent)
				done <- err
			}()
		}
		return []BackfillRecord{{Kind: KindOwnerRecord, Target: existing, Created: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}}, nil
	}
	unchanged := func() (bool, error) { return false, nil }
	preview, err := Backfill(root, "", snapshot, unchanged)
	if err != nil || !preview.DryRun || len(preview.Assignments) != 1 {
		t.Fatalf("preview = %#v, %v", preview, err)
	}
	if _, err := Backfill(root, preview.PlanSHA256, snapshot, unchanged); ErrorReason(err) != "history_changed" {
		t.Fatalf("changed-history confirmation = %v", err)
	}
	if calls != 4 {
		t.Fatalf("snapshot calls = %d, want 4", calls)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	stableRecords := []BackfillRecord{
		{Kind: KindOwnerRecord, Target: existing, Created: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
		{Kind: KindOwnerRecord, Target: concurrent, Created: time.Date(2026, 1, 2, 3, 4, 6, 0, time.UTC)},
	}
	stableSnapshot := func() ([]BackfillRecord, error) { return stableRecords, nil }
	stableUnchanged := func() (bool, error) { return true, nil }
	retry, err := Backfill(root, "", stableSnapshot, stableUnchanged)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Backfill(root, retry.PlanSHA256, stableSnapshot, stableUnchanged); err != nil {
		t.Fatal(err)
	}
	index, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if alias, found := index.Lookup(KindOwnerRecord, existing); !found || alias != fmt.Sprintf("OR-%04d", 2) {
		t.Fatalf("existing alias = %q, %v", alias, found)
	}
	if alias, found := index.Lookup(KindOwnerRecord, concurrent); !found || alias != fmt.Sprintf("OR-%04d", 1) {
		t.Fatalf("concurrent alias = %q, %v", alias, found)
	}
}
