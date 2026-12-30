package dispatch

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type finishEventCapture struct {
	settlements int
	events      []map[string]any
	eventErr    error
}

func (c *finishEventCapture) send(_ string, msg Message) (string, error) {
	if msg.Kind == format.KindDecision {
		c.settlements++
		return "settlement", nil
	}
	if msg.Context["event"] != nil {
		c.events = append(c.events, msg.Context)
		if c.eventErr != nil {
			return "", c.eventErr
		}
		return "event", nil
	}
	return "other", nil
}

func mergedFinishEventOperation(current *thread.Obligation, capture *finishEventCapture, withGO bool) operation {
	const head = "2222222222222222222222222222222222222222"
	o := operation{
		Request: Request{Item: "work-123", Actor: "lead", PR: 7},
		Result:  &Result{Thread: "work/work-123"},
		h:       history{requests: []*thread.Obligation{current}},
	}
	o.PullRequest = func(string, string, int) (DispatchPR, error) {
		return DispatchPR{Number: 7, Linked: true, Repo: "owner/repo", State: "MERGED", Commit: "1111111111111111111111111111111111111111", Head: head,
			MergedAt: current.Opener.RawTime.Add(2 * time.Hour)}, nil
	}
	o.Send = capture.send
	if withGO {
		o.h.reviews = []thread.Entry{
			{Kind: format.KindReviewRequest, ID: "request", Thread: "p2p/agy__builder", From: "builder", To: []string{"agy"}, RawTime: current.Opener.RawTime.Add(time.Hour),
				Context: map[string]any{"task_ref": "work-123", "handoff": map[string]any{"commit": head}}},
			{Kind: format.KindReviewResponse, ID: "go", Thread: "p2p/agy__builder", From: "agy", To: []string{"builder"}, Refs: []string{"request"}, RawTime: current.Opener.RawTime.Add(90 * time.Minute),
				Context: map[string]any{"review_verdict": map[string]any{"commit": head, "verdict": "go"}}},
		}
	}
	return o
}

func finishEventAssignment(closed bool) *thread.Obligation {
	return &thread.Obligation{
		Opener:    &thread.Entry{ID: "assignment", RawTime: time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC), Context: map[string]any{format.TaskRefKey: "work-123"}},
		Owner:     thread.Participant{Handle: "builder"},
		Requester: thread.Participant{Handle: "lead"},
		Closed:    closed,
	}
}

// Regression for agent-message-queue-crdo4: a verified finish --pr records
// the builder's delivery, records only an exact-head AMQ GO, and completes
// missing evidence on replay without settling the task again.
func TestFinishMergedPREmitsAssigneeDeliveryAndVerifiedReview(t *testing.T) {
	t.Run("open with exact head GO then replay", func(t *testing.T) {
		current := finishEventAssignment(false)
		capture := &finishEventCapture{}
		o := mergedFinishEventOperation(current, capture, true)
		if err := o.finish(nil); err != nil {
			t.Fatal(err)
		}
		if capture.settlements != 1 || len(capture.events) != 2 {
			t.Fatalf("settlements=%d events=%+v", capture.settlements, capture.events)
		}
		delivered, reviewed := capture.events[0], capture.events[1]
		mergedAt := current.Opener.RawTime.Add(2 * time.Hour).UTC().Format(time.RFC3339Nano)
		if delivered["event"] != "delivered" || delivered["seat"] != "builder" || delivered["merged_at"] != mergedAt || reviewed["event"] != "reviewed" || reviewed["reviewer"] != "agy" {
			t.Fatalf("delivered=%+v reviewed=%+v", delivered, reviewed)
		}
		current.Closed = true
		for _, context := range capture.events {
			o.h.events = append(o.h.events, thread.Entry{Labels: []string{"task:work-123"}, Context: context})
		}
		if err := o.finish(nil); err != nil {
			t.Fatal(err)
		}
		if capture.settlements != 1 || len(capture.events) != 2 {
			t.Fatalf("replay changed settlement/events: settlements=%d events=%+v", capture.settlements, capture.events)
		}
	})

	t.Run("open without GO records delivery alone", func(t *testing.T) {
		current := finishEventAssignment(false)
		capture := &finishEventCapture{}
		o := mergedFinishEventOperation(current, capture, false)
		if err := o.finish(nil); err != nil {
			t.Fatal(err)
		}
		if capture.settlements != 1 || len(capture.events) != 1 || capture.events[0]["event"] != "delivered" || capture.events[0]["seat"] != "builder" {
			t.Fatalf("settlements=%d events=%+v", capture.settlements, capture.events)
		}
	})

	t.Run("closed backfill without GO", func(t *testing.T) {
		current := finishEventAssignment(true)
		capture := &finishEventCapture{}
		o := mergedFinishEventOperation(current, capture, false)
		if err := o.finish(nil); err != nil {
			t.Fatal(err)
		}
		if capture.settlements != 0 || len(capture.events) != 1 || capture.events[0]["event"] != "delivered" || capture.events[0]["seat"] != "builder" {
			t.Fatalf("settlements=%d events=%+v", capture.settlements, capture.events)
		}
	})

	// Review of #3191: a seat that only reports the merge to the requester
	// left the delivery unrecorded.
	t.Run("another seat records the delivery", func(t *testing.T) {
		current := finishEventAssignment(false)
		capture := &finishEventCapture{}
		o := mergedFinishEventOperation(current, capture, false)
		o.Actor = "reviewer"
		if err := o.finish(nil); err != nil {
			t.Fatal(err)
		}
		if capture.settlements != 0 || o.Result.BusClosed || len(capture.events) != 1 || capture.events[0]["seat"] != "builder" {
			t.Fatalf("settlements=%d closed=%v events=%+v", capture.settlements, o.Result.BusClosed, capture.events)
		}
	})

	t.Run("disposition records no delivery", func(t *testing.T) {
		current := finishEventAssignment(false)
		capture := &finishEventCapture{}
		o := mergedFinishEventOperation(current, capture, true)
		o.Disposition, o.PR = "done", 0
		if err := o.finish(nil); err != nil {
			t.Fatal(err)
		}
		if capture.settlements != 1 || len(capture.events) != 0 {
			t.Fatalf("settlements=%d events=%+v", capture.settlements, capture.events)
		}
	})

	t.Run("event failure is best effort", func(t *testing.T) {
		current := finishEventAssignment(false)
		capture := &finishEventCapture{eventErr: errors.New("event store unavailable")}
		o := mergedFinishEventOperation(current, capture, false)
		if err := o.finish(nil); err != nil {
			t.Fatalf("event failure failed finish: %v", err)
		}
		if capture.settlements != 1 || len(capture.events) != 1 {
			t.Fatalf("settlements=%d events=%+v", capture.settlements, capture.events)
		}
	})
}

// Review of #3191: a delivery that the builder reported on another thread was
// recorded a second time.
func TestHistoryFindsTaskEventOnAnotherThread(t *testing.T) {
	const commit = "1111111111111111111111111111111111111111"
	root := t.TempDir()
	dir := filepath.Join(root, "agents", "lead", "inbox", "new")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	id := "2026-12-30T10-00-00.000Z_pid1_00000001"
	data, err := (format.Message{Header: format.Header{
		Schema: 1, ID: id, From: "builder", To: []string{"lead"}, Thread: "p2p/builder__lead", Kind: format.KindStatus,
		Created: "2026-12-30T10:00:00Z", Labels: []string{"done", "task:work-123"},
		Context: map[string]any{"event": "delivered", "task": "work-123", "sha": commit, "size": "S"},
	}}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := loadHistory(thread.ScanRoot{Root: root}, "work/work-123", "work-123")
	if err != nil {
		t.Fatal(err)
	}
	o := operation{Request: Request{Item: "work-123"}, h: h}
	if delivered, _ := o.recordedLandingEvents(commit); !delivered {
		t.Fatalf("delivery on another thread is not found: %+v", h.events)
	}
}
