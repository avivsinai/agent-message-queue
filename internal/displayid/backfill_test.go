package displayid

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// PR review: a native commit during the first backfill could miss numbering.
func TestBackfillAllocatesRecordInLockedWindow(t *testing.T) {
	root := writerRoot(t)
	existing := Target{Root: "base", ID: testMessageID}
	concurrent := Target{Root: "base", ID: testMessageID + "-concurrent"}
	calls := 0
	done := make(chan error, 1)
	snapshot := func() ([]BackfillRecord, error) {
		calls++
		if calls == 3 {
			if _, err := os.Lstat(filepath.Join(root.Base(), SidecarPath)); !os.IsNotExist(err) {
				t.Fatalf("sidecar exists inside first backfill: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(root.Base(), SidecarLockPath)); err != nil {
				t.Fatalf("backfill lockfile is absent: %v", err)
			}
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
	if _, err := Backfill(root, preview.PlanSHA256, snapshot, unchanged); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("snapshot calls = %d, want 3", calls)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	index, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if alias, found := index.Lookup(KindOwnerRecord, existing); !found || alias != fmt.Sprintf("OR-%04d", 1) {
		t.Fatalf("existing alias = %q, %v", alias, found)
	}
	if alias, found := index.Lookup(KindOwnerRecord, concurrent); !found || alias != fmt.Sprintf("OR-%04d", 2) {
		t.Fatalf("concurrent alias = %q, %v", alias, found)
	}
}
