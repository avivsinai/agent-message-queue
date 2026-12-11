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
// joins CI and review without a hand-typed delivery event.
func TestLandEmitsDeliveredAndReviewedEvents(t *testing.T) {
	commit := "1111111111111111111111111111111111111111"
	head := "2222222222222222222222222222222222222222"
	var delivered, reviewed map[string]any
	o := operation{
		Request: Request{Item: "work-123", Actor: "codex-lead"},
		Result:  &Result{Thread: "work/work-123", Landing: &LandingResult{Review: "go-1"}},
		h: history{reviews: []thread.Entry{
			{Kind: format.KindReviewResponse, ID: "fix-1", Thread: "work/work-123"},
			{Kind: format.KindReviewResponse, ID: "go-1", Thread: "work/work-123"},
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
// review pair; a partially lost pair is completed, not duplicated.
func TestLandEventsAreReplaySafe(t *testing.T) {
	commit := "1111111111111111111111111111111111111111"
	new := operation{
		Request: Request{Item: "work-1", Actor: "lead"},
		Result:  &Result{Thread: "work/work-1"},
		h: history{messages: []thread.Entry{
			{Context: map[string]any{"event": "delivered", "sha": commit}},
		}},
	}
	var events []string
	new.Send = func(threadID string, msg Message) (string, error) {
		events = append(events, msg.Context["event"].(string))
		return "id", nil
	}
	pr := source.DispatchPR{Number: 1, Repo: "owner/repo", State: "MERGED", Commit: commit, Head: "h"}
	new.emitLandingEvents(pr, []approval{{response: thread.Entry{ID: "go", From: "agy"}}})
	// delivered already recorded for this merge; only reviewed is completed.
	if len(events) != 1 || events[0] != "reviewed" {
		t.Fatalf("replay emitted %v, want only reviewed", events)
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
