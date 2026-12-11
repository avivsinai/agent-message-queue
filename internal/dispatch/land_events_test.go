package dispatch

import (
	"errors"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// A verified land records the delivered and reviewed task events so the retro
// joins CI and review without a hand-typed delivery event. The round resolves
// P2P verdicts through their referenced requests, across revisions.
func TestLandEmitsDeliveredAndReviewedEvents(t *testing.T) {
	commit := "1111111111111111111111111111111111111111"
	head := "2222222222222222222222222222222222222222"
	var delivered, reviewed map[string]any
	o := operation{
		Request: Request{Item: "work-123", Actor: "codex-lead"},
		Result:  &Result{Thread: "work/work-123", Landing: &LandingResult{Review: "go-1"}},
		h: history{reviews: []thread.Entry{
			{Kind: format.KindReviewRequest, ID: "req1", Thread: "p2p/agy__builder", From: "builder", To: []string{"agy"}, Context: map[string]any{"task_ref": "work-123", "handoff": map[string]any{"commit": commit}}},
			{Kind: format.KindReviewResponse, ID: "fix-1", Thread: "p2p/agy__builder", From: "agy", To: []string{"builder"}, Refs: []string{"req1"}, Context: map[string]any{"review_verdict": map[string]any{"commit": commit, "verdict": "changes_requested"}}},
			{Kind: format.KindReviewRequest, ID: "req2", Thread: "p2p/agy__builder", From: "builder", To: []string{"agy"}, Context: map[string]any{"task_ref": "work-123", "handoff": map[string]any{"commit": head}}},
			{Kind: format.KindReviewResponse, ID: "go-1", Thread: "p2p/agy__builder", From: "agy", To: []string{"builder"}, Refs: []string{"req2"}, Context: map[string]any{"review_verdict": map[string]any{"commit": head, "verdict": "go"}}},
			// An unrelated item's verdict must not inflate this PR's round.
			{Kind: format.KindReviewResponse, ID: "other", Thread: "work/other"},
		}},
	}
	o.Send = func(threadID string, msg Message) (string, error) {
		if msg.Label != "task:work-123" {
			t.Fatalf("label = %q", msg.Label)
		}
		switch msg.Context["event"] {
		case "delivered":
			delivered = msg.Context
		case "reviewed":
			reviewed = msg.Context
		}
		return "event-id", nil
	}
	pr := source.DispatchPR{Number: 7, Repo: "owner/repo", Origin: "git@github.com:Owner/Repo.git", State: "MERGED", Commit: commit, Head: head, Additions: 307, Deletions: 28}
	reviews := []approval{{response: thread.Entry{ID: "go-1", From: "agy", RawTime: time.Now()}}}
	o.emitLandingEvents(pr, reviews)

	if delivered["sha"] != commit || delivered["head"] != head || delivered["repository"] != "owner/repo" {
		t.Fatalf("delivered = %+v", delivered)
	}
	if delivered["pr"] != 7 || delivered["task"] != "work-123" || delivered["size"] != "L" {
		t.Fatalf("delivered identity/size = %+v", delivered)
	}
	if reviewed["verdict"] != "pass" || reviewed["reviewer"] != "agy" || reviewed["round"] != 2 {
		t.Fatalf("reviewed = %+v", reviewed)
	}
	if reviewed["false_done"] != false || reviewed["sha"] != commit {
		t.Fatalf("reviewed = %+v", reviewed)
	}
}

// A retried land of an already-merged PR must not record a second delivery or
// review pair; a partially lost pair is completed, not duplicated. Only typed
// task evidence for this item suppresses emission.
func TestLandEventsAreReplaySafe(t *testing.T) {
	commit := "1111111111111111111111111111111111111111"
	for _, test := range []struct {
		name     string
		prior    []thread.Entry
		wantSent []string
	}{
		{
			name:     "delivery recorded, review completed",
			prior:    []thread.Entry{{Labels: []string{"task:work-1"}, Context: map[string]any{"event": "delivered", "task": "work-1", "sha": commit}}},
			wantSent: []string{"reviewed"},
		},
		{
			name: "both recorded, nothing resent",
			prior: []thread.Entry{
				{Labels: []string{"task:work-1"}, Context: map[string]any{"event": "delivered", "task": "work-1", "sha": commit}},
				{Labels: []string{"task:work-1"}, Context: map[string]any{"event": "reviewed", "task": "work-1", "verdict": "pass", "sha": commit}},
			},
			wantSent: nil,
		},
		{
			name:     "unlabelled free-form context does not suppress",
			prior:    []thread.Entry{{Context: map[string]any{"event": "delivered", "task": "work-1", "sha": commit}}},
			wantSent: []string{"delivered", "reviewed"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			o := operation{
				Request: Request{Item: "work-1", Actor: "lead"},
				Result:  &Result{Thread: "work/work-1"},
				h:       history{messages: test.prior},
			}
			var events []string
			o.Send = func(threadID string, msg Message) (string, error) {
				events = append(events, msg.Context["event"].(string))
				return "id", nil
			}
			pr := source.DispatchPR{Number: 1, Repo: "owner/repo", State: "MERGED", Commit: commit, Head: "h"}
			o.emitLandingEvents(pr, []approval{{response: thread.Entry{ID: "go", From: "agy"}}})
			if len(events) != len(test.wantSent) {
				t.Fatalf("replay emitted %v, want %v", events, test.wantSent)
			}
			for i := range events {
				if events[i] != test.wantSent[i] {
					t.Fatalf("replay emitted %v, want %v", events, test.wantSent)
				}
			}
		})
	}
}

// A review is withheld until its delivery is durably recorded, so a review
// never precedes its delivery in the retro.
func TestLandWithholdsReviewUntilDelivered(t *testing.T) {
	commit := "1111111111111111111111111111111111111111"
	o := operation{Request: Request{Item: "work-1", Actor: "lead"}, Result: &Result{Thread: "work/work-1"}}
	var events []string
	o.Send = func(threadID string, msg Message) (string, error) {
		event := msg.Context["event"].(string)
		events = append(events, event)
		if event == "delivered" {
			return "", errors.New("delivery send failed")
		}
		return "id", nil
	}
	pr := source.DispatchPR{Number: 1, Repo: "owner/repo", State: "MERGED", Commit: commit, Head: "h"}
	o.emitLandingEvents(pr, []approval{{response: thread.Entry{ID: "go", From: "agy"}}})
	if len(events) != 1 || events[0] != "delivered" {
		t.Fatalf("review sent before a failed delivery: %v", events)
	}
}

// A retro event failure must not fail an already-landed PR. Send is reached
// with a valid merge commit and its error is swallowed.
func TestLandEventFailureDoesNotFailLand(t *testing.T) {
	called := false
	o := operation{Request: Request{Item: "work-1", Actor: "lead"}, Result: &Result{Thread: "work/work-1"}}
	o.Send = func(string, Message) (string, error) {
		called = true
		return "", errors.New("send refused")
	}
	o.emitLandingEvents(source.DispatchPR{Number: 1, Repo: "owner/repo", State: "MERGED", Commit: "1111111111111111111111111111111111111111", Head: "h"}, []approval{{response: thread.Entry{ID: "go", From: "agy"}}})
	if !called {
		t.Fatal("valid merge never reached Send")
	}
}

func TestLandNoteRound(t *testing.T) {
	commit := "1111111111111111111111111111111111111111"
	head := "2222222222222222222222222222222222222222"
	var delivered, reviewed map[string]any
	o := operation{
		Request: Request{Item: "work-123", Actor: "codex-lead"},
		Result:  &Result{Thread: "work/work-123", Landing: &LandingResult{Review: "go-1"}},
		h: history{reviews: []thread.Entry{
			{Kind: format.KindReviewRequest, ID: "req1", Thread: "p2p/agy__builder", From: "builder", To: []string{"agy"}, Context: map[string]any{"task_ref": "work-123", "handoff": map[string]any{"commit": commit}}},
			{Kind: format.KindReviewResponse, ID: "fix-1", Thread: "p2p/agy__builder", From: "agy", To: []string{"builder"}, Refs: []string{"req1"}, Context: map[string]any{"review_verdict": map[string]any{"commit": commit, "verdict": "changes_requested"}}},
			{Kind: format.KindReviewRequest, ID: "req2", Thread: "p2p/agy__builder", From: "builder", To: []string{"agy"}, Context: map[string]any{"task_ref": "work-123", "handoff": map[string]any{"commit": head}}},
			{Kind: format.KindReviewResponse, ID: "go-1", Thread: "p2p/agy__builder", From: "agy", To: []string{"builder"}, Refs: []string{"req2"}, Context: map[string]any{"review_verdict": map[string]any{"commit": head, "verdict": "go"}}},
			{Kind: format.KindReviewResponse, ID: "note", Thread: "p2p/agy__builder", From: "agy", To: []string{"builder"}, Refs: []string{"req2"}, Body: "Still looking"},
			// An unrelated item's verdict must not inflate this PR's round.
			{Kind: format.KindReviewResponse, ID: "other", Thread: "work/other"},
		}},
	}
	o.Send = func(threadID string, msg Message) (string, error) {
		if msg.Label != "task:work-123" {
			t.Fatalf("label = %q", msg.Label)
		}
		switch msg.Context["event"] {
		case "delivered":
			delivered = msg.Context
		case "reviewed":
			reviewed = msg.Context
		}
		return "event-id", nil
	}
	pr := source.DispatchPR{Number: 7, Repo: "owner/repo", Origin: "git@github.com:Owner/Repo.git", State: "MERGED", Commit: commit, Head: head, Additions: 307, Deletions: 28}
	reviews := []approval{{response: thread.Entry{ID: "go-1", From: "agy", RawTime: time.Now()}}}
	o.emitLandingEvents(pr, reviews)

	if delivered["sha"] != commit || delivered["head"] != head || delivered["repository"] != "owner/repo" {
		t.Fatalf("delivered = %+v", delivered)
	}
	if delivered["pr"] != 7 || delivered["task"] != "work-123" || delivered["size"] != "L" {
		t.Fatalf("delivered identity/size = %+v", delivered)
	}
	if reviewed["verdict"] != "pass" || reviewed["reviewer"] != "agy" || reviewed["round"] != 2 {
		t.Fatalf("reviewed = %+v", reviewed)
	}
	if reviewed["false_done"] != false || reviewed["sha"] != commit {
		t.Fatalf("reviewed = %+v", reviewed)
	}
}
