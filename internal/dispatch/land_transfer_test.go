package dispatch

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// A lead can move a review after a typed transfer; prose has no transfer authority.
func TestLandEvidenceAcceptsTypedTransferButNotProse(t *testing.T) {
	const head = "80ef0901ad9a7ab0ac288422437bb300270e846f"
	assignment := &thread.Obligation{Opener: &thread.Entry{ID: "todo-1"}, Owner: thread.Participant{Handle: "builder"}}
	for _, test := range []struct {
		name       string
		transfer   map[string]any
		body       string
		wantReview string
		wantError  string
	}{
		{
			name:       "typed transfer and another reviewer GO",
			transfer:   map[string]any{"verdict": boardcontract.ReviewVerdictTransferred, "commit": head, "transfer_to": "agy"},
			wantReview: "go-1",
		},
		{
			name:      "untyped transfer prose still refuses",
			body:      "No verdict from me; agy has this review",
			wantError: "has no typed verdict",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			transferContext := map[string]any{}
			if test.transfer != nil {
				transferContext[boardcontract.ReviewVerdictKey] = test.transfer
			}
			transfer := thread.Entry{Kind: format.KindReviewResponse, ID: "transfer-1", RawTime: time.Now(), Thread: "p2p/builder__codex-lead", From: "codex-lead", To: []string{"builder"}, Refs: []string{"req1"}, Context: transferContext, Body: test.body}
			if test.body != "" {
				path := filepath.Join(t.TempDir(), "transfer-1.md")
				raw, marshalErr := (format.Message{Header: format.Header{ID: transfer.ID}, Body: test.body}).Marshal()
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				if writeErr := os.WriteFile(path, raw, 0o600); writeErr != nil {
					t.Fatal(writeErr)
				}
				transfer.Occurrences = []thread.Occurrence{{Path: path}}
			}
			h := history{reviews: []thread.Entry{
				{Kind: format.KindReviewRequest, ID: "req1", RawTime: time.Now(), Thread: "p2p/builder__codex-lead", From: "builder", To: []string{"codex-lead"}, Context: map[string]any{"task_ref": "work-123", "handoff": map[string]any{"commit": head}}},
				transfer,
				{Kind: format.KindReviewRequest, ID: "req2", RawTime: time.Now(), Thread: "p2p/agy__builder", From: "builder", To: []string{"agy"}, Context: map[string]any{"task_ref": "work-123", "handoff": map[string]any{"commit": head}}},
				{Kind: format.KindReviewResponse, ID: "go-1", RawTime: time.Now(), Thread: "p2p/agy__builder", From: "agy", To: []string{"builder"}, Refs: []string{"req2"}, Context: map[string]any{boardcontract.ReviewVerdictKey: map[string]any{"verdict": boardcontract.ReviewVerdictGo, "commit": head}}},
			}}
			got, err := h.approvals("work/work-123", "work-123", head, assignment)
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("approvals error = %v, want %q", err, test.wantError)
				}
				return
			}
			if err != nil || len(got) != 1 || got[0].response.ID != test.wantReview {
				t.Fatalf("approvals = %+v, err = %v; want %q", got, err, test.wantReview)
			}
		})
	}
}

// Regression for #2439: an untyped review response is not reviewer disagreement.
func TestLandEvidenceExplainsUntypedReview(t *testing.T) {
	const head = "80ef0901ad9a7ab0ac288422437bb300270e846f"
	body := "Verdict: GO on #2439 at " + head
	path := filepath.Join(t.TempDir(), "response.md")
	raw, err := (format.Message{Header: format.Header{ID: "response-1"}, Body: body}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	h := history{reviews: []thread.Entry{
		{Kind: format.KindReviewRequest, ID: "req1", RawTime: time.Now(), Thread: "work/work-123", From: "builder", To: []string{"codex-lead"}, Context: map[string]any{"task_ref": "work-123", "handoff": map[string]any{"commit": head}}},
		{Kind: format.KindReviewResponse, ID: "response-1", RawTime: time.Now(), Thread: "work/work-123", From: "codex-lead", To: []string{"builder"}, Refs: []string{"req1"}, Occurrences: []thread.Occurrence{{Path: path}}},
	}}
	assignment := &thread.Obligation{Opener: &thread.Entry{ID: "todo-1"}, Owner: thread.Participant{Handle: "builder"}}
	got, err := h.approvals("work/work-123", "work-123", head, assignment)
	want := "review response from codex-lead on " + head + " has no typed verdict: reply to the review request with amq reply --kind review_response --verdict go"
	if got != nil || err == nil || err.Error() != "review_untyped: "+want {
		t.Fatalf("approvals = %+v, err = %v; want review_untyped: %s", got, err, want)
	}
	var refusal *ReviewRefusal
	if !errors.As(err, &refusal) || refusal.Reason != "review_untyped" {
		t.Fatalf("approval error = %#v; want review_untyped ReviewRefusal", err)
	}
}

// Disagreement takes precedence over an untyped response, independent of map order.
func TestLandEvidenceDisagreementPrecedesUntypedReview(t *testing.T) {
	const head = "80ef0901ad9a7ab0ac288422437bb300270e846f"
	assignment := &thread.Obligation{Opener: &thread.Entry{ID: "todo-1"}, Owner: thread.Participant{Handle: "builder"}}
	path := filepath.Join(t.TempDir(), "untyped.md")
	raw, err := (format.Message{Header: format.Header{ID: "untyped-1"}, Body: "Verdict: GO on #2439 at " + head}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	h := history{reviews: []thread.Entry{
		{Kind: format.KindReviewRequest, ID: "req1", RawTime: time.Now(), Thread: "work/work-123", From: "builder", To: []string{"codex-lead"}, Context: map[string]any{"task_ref": "work-123", "handoff": map[string]any{"commit": head}}},
		{Kind: format.KindReviewResponse, ID: "untyped-1", RawTime: time.Now(), Thread: "work/work-123", From: "codex-lead", To: []string{"builder"}, Refs: []string{"req1"}, Occurrences: []thread.Occurrence{{Path: path}}},
		{Kind: format.KindReviewRequest, ID: "req2", RawTime: time.Now(), Thread: "work/work-123", From: "builder", To: []string{"agy"}, Context: map[string]any{"task_ref": "work-123", "handoff": map[string]any{"commit": head}}},
		{Kind: format.KindReviewResponse, ID: "changes-1", RawTime: time.Now(), Thread: "work/work-123", From: "agy", To: []string{"builder"}, Refs: []string{"req2"}, Context: map[string]any{boardcontract.ReviewVerdictKey: map[string]any{"verdict": boardcontract.ReviewVerdictChangesRequested, "commit": head}}},
	}}
	for i := 0; i < 100; i++ {
		got, err := h.approvals("work/work-123", "work-123", head, assignment)
		var refusal *ReviewRefusal
		if got != nil || !errors.As(err, &refusal) || refusal.Reason != "review_disagreement" {
			t.Fatalf("approvals = %+v, err = %v; want review_disagreement", got, err)
		}
	}
}
