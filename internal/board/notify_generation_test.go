package board

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Review, 2026-11-29: checking the committed generation after ReadContext
// retained the full read and made every quiet floor pass expensive again.
func TestNotifyUsesCommittedSnapshotWithoutAFullRead(t *testing.T) {
	store := noticeStore(t)
	state, err := store.ReadContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range state.Messages {
		if err := os.WriteFile(filepath.Join(store.Dir, "evidence", message.EvidenceHash+".json"), []byte("bad"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	plan := NotifyPlan{Sender: "floor", Recipients: []string{"lead"}, Roster: []RosterEntry{{Handle: "floor", ValidHandle: true}, {Handle: "lead", ValidHandle: true}}, Store: store, Config: DefaultConfig(), Published: &state}
	report := Notify(context.Background(), plan)
	if !report.Evaluated || report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("committed snapshot was read again: %+v", report)
	}
}

// Review, 2026-11-29: an unrecoverable generation probe must retain the stale
// refusal while the notify lock releases for the next blocking attempt.
func TestNotifyGenerationProbeFailure(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	state, err := store.CommitState(context.Background(), Acquisition{ProjectID: projectID, Input: acquisitionTestInput(t.TempDir(), time.Now())})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, "journal.jsonl"), []byte("not-json\n"), 0600); err != nil {
		t.Fatal(err)
	}
	plan := NotifyPlan{Sender: "floor", Recipients: []string{"lead"}, Roster: []RosterEntry{{Handle: "floor", ValidHandle: true}, {Handle: "lead", ValidHandle: true}}, Store: store, Config: DefaultConfig(), Published: &state}
	first := Notify(context.Background(), plan)
	if first.Evaluated || first.Err == nil {
		t.Fatalf("failed generation probe was treated as an unchanged snapshot: %+v", first)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, "floor-notices.json"), []byte("bad ledger"), 0600); err != nil {
		t.Fatal(err)
	}
	second := Notify(context.Background(), plan)
	if second.NoticeErr == nil {
		t.Fatalf("notify lock remained held after probe failure: %+v", second)
	}
}
