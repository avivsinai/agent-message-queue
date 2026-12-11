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
		Result:  &Result{Landing: &LandingResult{Review: "go-1"}},
		h: history{reviews: []thread.Entry{
			{Kind: format.KindReviewResponse, ID: "fix-1"},
			{Kind: format.KindReviewResponse, ID: "go-1"},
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
	pr := source.DispatchPR{Number: 7, Repo: "owner/repo", Origin: "git@github.com:owner/repo.git", State: "MERGED", Commit: commit, Head: head}
	reviews := []approval{{response: thread.Entry{ID: "go-1", From: "agy", RawTime: time.Now()}}}
	o.emitLandingEvents(pr, reviews)

	if delivered["sha"] != commit || delivered["head"] != head || delivered["repository"] != "owner/repo" {
		t.Fatalf("delivered = %+v", delivered)
	}
	if delivered["pr"] != 7 || delivered["task"] != "work-123" {
		t.Fatalf("delivered identity = %+v", delivered)
	}
	if reviewed["verdict"] != "pass" || reviewed["reviewer"] != "agy" || reviewed["round"] != 2 {
		t.Fatalf("reviewed = %+v", reviewed)
	}
	if reviewed["false_done"] != false {
		t.Fatalf("reviewed false_done = %v", reviewed["false_done"])
	}
}

// A retro event failure must not fail an already-landed PR.
func TestLandEventFailureDoesNotFailLand(t *testing.T) {
	o := operation{Request: Request{Item: "work-1", Actor: "lead"}, Result: &Result{}}
	o.Send = func(string, Message) (string, error) { return "", errors.New("send refused") }
	o.emitLandingEvents(source.DispatchPR{Number: 1, Commit: "a", Head: "b"}, []approval{{response: thread.Entry{ID: "go"}}})
}
