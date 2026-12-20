package board

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// A quiet floor tick reread request evidence and missed the next tick's
// crossed seat-stall threshold. Reused evidence must not freeze that clock.
func TestFloorQuietPassReadsEvidenceOnceAndAdvancesStalls(t *testing.T) {
	plan, start := floorProjectionFixture(t)
	reads := map[string]bool{}
	original := openWatchEvidence
	openWatchEvidence = func(path string, max int64) (*os.File, os.FileInfo, error) {
		reads[path] = true
		return original(path, max)
	}
	t.Cleanup(func() { openWatchEvidence = original })
	first := Notify(context.Background(), plan)
	if first.Err != nil || len(first.Model.openWork) != 1 || len(reads) == 0 || plan.Memo.index == nil {
		t.Fatalf("first projection: open=%+v evidence reads=%d err=%v", first.Model.openWork, len(reads), first.Err)
	}
	for path := range reads {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	plan.Now = func() time.Time { return start.Add(2 * time.Minute) }
	second := Notify(context.Background(), plan)
	if second.Err != nil || plan.Memo.index == nil {
		t.Fatalf("second floor tick did not retain the request graph: %v", second.Err)
	}
	problems, err := Check(second.Model, plan.Config, second.Model.GeneratedAt)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, problem := range problems {
		if problem.Kind == ProblemSeatStalled && problem.Handle == "lead" {
			found = true
		}
	}
	if !found {
		t.Fatalf("second tick did not report the crossed stall threshold: %+v", problems)
	}
}

// PR #2780 review: a transient read error was retained as an empty envelope,
// so the next quiet tick projected successfully without retrying the evidence.
func TestFloorQuietPassRetriesTransientEvidenceRead(t *testing.T) {
	plan, _ := floorProjectionFixture(t)
	original := openWatchEvidence
	reads := 0
	fail := false
	openWatchEvidence = func(path string, max int64) (*os.File, os.FileInfo, error) {
		reads++
		if fail {
			fail = false
			return nil, nil, &os.PathError{Op: "open", Path: path, Err: errors.New("transient open failure")}
		}
		return original(path, max)
	}
	t.Cleanup(func() { openWatchEvidence = original })
	if report := Notify(context.Background(), plan); report.Err != nil {
		t.Fatal(report.Err)
	}
	plan.Memo.envelopes = nil
	fail = true
	first := Notify(context.Background(), plan)
	if first.Err == nil {
		t.Fatal("first floor tick ignored the transient evidence failure")
	}
	beforeRetry := reads
	second := Notify(context.Background(), plan)
	if second.Err != nil {
		t.Fatalf("second floor tick did not recover: %v", second.Err)
	}
	if reads == beforeRetry {
		t.Fatalf("second floor tick reused the empty result without retrying evidence: first=%d second=%d", beforeRetry, reads)
	}
	t.Logf("evidence reads: first=%d second=%d", beforeRetry, reads)
}

// Merged #2780 cached a missing evidence read as an empty successful
// envelope. Every later quiet tick must retain the evidence error instead.
func TestFloorQuietPassRetriesMissingEvidence(t *testing.T) {
	plan, _ := floorProjectionFixture(t)
	original := openWatchEvidence
	reads := map[string]bool{}
	openWatchEvidence = func(path string, max int64) (*os.File, os.FileInfo, error) {
		reads[path] = true
		return original(path, max)
	}
	t.Cleanup(func() { openWatchEvidence = original })
	if report := Notify(context.Background(), plan); report.Err != nil {
		t.Fatal(report.Err)
	}
	for path := range reads {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	plan.Memo.envelopes = nil
	if report := Notify(context.Background(), plan); report.Err == nil {
		t.Fatal("first quiet tick ignored missing evidence")
	}
	if report := Notify(context.Background(), plan); report.Err == nil {
		t.Fatal("second quiet tick accepted cached empty evidence without an error")
	}
}

func floorProjectionFixture(t *testing.T) (NotifyPlan, time.Time) {
	t.Helper()
	store := noticeStore(t)
	plan, _ := noticeTestPlan(t, store)
	start := time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)
	initial, err := store.ReadContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	request := thread.Entry{ID: "request", From: "lead", To: []string{"worker"}, Thread: "work/request", Subject: "work", Kind: "todo", Created: start.Add(-time.Hour).Format(time.RFC3339), NewsBy: start.Add(2 * time.Hour).Format(time.RFC3339)}
	progress := thread.Entry{ID: "progress", From: "worker", To: []string{"lead"}, Thread: request.Thread, Subject: "working", Kind: "status", Refs: []string{request.ID}, Created: start.Add(-time.Minute).Format(time.RFC3339)}
	var messages []Message
	var evidence [][]byte
	for _, entry := range []thread.Entry{request, progress} {
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, MessageFromEntry(store.BaseRoot, store.BaseRoot, "s1", entry, evidenceDigest(raw)))
		evidence = append(evidence, raw)
	}
	if err := store.Commit(context.Background(), Acquisition{ProjectID: initial.ProjectID, Messages: messages, Evidence: evidence, Input: Input{Results: []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK, ObservedAt: start}}}}}); err != nil {
		t.Fatal(err)
	}
	_, err = store.PublishWatchPass(context.Background(), Acquisition{
		ProjectID: initial.ProjectID,
		Input: Input{Config: plan.Config, Now: start, Results: []NamedResult{{Name: "amq", Result: Result{
			Status: StatusOK, ObservedAt: start,
			AMQ:    &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: store.BaseRoot}}},
			Roster: []RosterEntry{{Session: "s1", Handle: "lead", ValidHandle: true, Counted: true, UnreadCount: 1, OldestUnreadAgeSeconds: 29 * 60, EligibleCount: 1, OldestEligibleUnreadAgeSeconds: 29 * 60, LastSentAt: start.Add(-time.Hour), PresenceSource: "notifier_live"}},
		}}}},
	}, Snapshot{}, func() time.Time { return start })
	if err != nil {
		t.Fatal(err)
	}
	published, err := store.readWatchView(context.Background(), Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	plan.Published = &published
	plan.Obligations = NewObligationState()
	plan.Memo = NewRequestMemo()
	plan.Now = func() time.Time { return start }
	return plan, start
}
