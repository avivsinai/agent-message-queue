package dispatch

import (
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// ModelRefusal identifies the action an operator can take before retrying land.
type ModelRefusal struct {
	Reason string
	Detail string
}

func (e *ModelRefusal) Error() string { return e.Reason + ": " + e.Detail }

func (e *ModelRefusal) Unwrap() error { return exitcode.ActionRequiredError("%s", e.Detail) }

func (o *operation) selectReview(reviews []approval) (string, error) {
	if o.LoadReviewModels == nil {
		return "", &ModelRefusal{"review_model_policy_invalid", "missing base-root policy reader"}
	}
	snapshot, release, err := o.LoadReviewModels()
	if err != nil {
		return "", err
	}
	if release != nil {
		defer release()
	}
	if snapshot == nil {
		return reviews[0].response.ID, nil
	}
	var first *ModelRefusal
	for _, review := range reviews {
		refusal := compareReviewModels(*snapshot, o.Root.Session, review)
		if refusal == nil {
			return review.response.ID, nil
		}
		if first == nil || refusal.Reason == "review_model_source_unavailable" {
			first = refusal
		}
	}
	return "", first
}

func compareReviewModels(s board.Snapshot, session string, review approval) *ModelRefusal {
	if review.handoff.ID == "" {
		return &ModelRefusal{"review_model_unknown", "missing exact-head builder handoff; request a bound review"}
	}
	if refusal := reviewSourceCoverage(s, review.response.RawTime); refusal != nil {
		return refusal
	}
	var ids [2]string
	for i, event := range []thread.Entry{review.handoff, review.response} {
		seat := usage.RosterKey{Session: session, Handle: event.From}
		model := s.ModelAt(seat, event.RawTime)
		if model.Status != board.ModelConfirmed {
			if model.Reason == "team_record_unavailable" || model.Reason == "team_record_unreadable" {
				return &ModelRefusal{"review_model_source_unavailable", fmt.Sprintf("team record for %s/%s unavailable; restore it and retry land", session, event.From)}
			}
			return &ModelRefusal{"review_model_unknown", fmt.Sprintf("%s/%s at %s: %s %s; obtain confirmed seat evidence or request a new review", session, event.From, event.Created, model.Status, model.Reason)}
		}
		ids[i] = model.Model
	}
	if board.SameModel(ids[0], ids[1]) {
		return &ModelRefusal{"review_model_same", fmt.Sprintf("%s and %s used %s; obtain a different-model GO", review.handoff.From, review.response.From, ids[0])}
	}
	return nil
}

// A landing decision can use a published read only if it covers the GO.
// The usage reader drops model transitions for the whole pass on any partial account.
func reviewSourceCoverage(s board.Snapshot, at time.Time) *ModelRefusal {
	amqComplete := false
	for _, source := range s.Input.Results {
		if source.Name == "amq" {
			r := source.Result
			amqComplete = r.Status == board.StatusOK && !r.ReadFailed && !r.Coverage.Partial() && r.AMQ != nil && !r.ObservedAt.Before(at)
			break
		}
	}
	if !amqComplete {
		return unavailableReviewSource("AMQ")
	}
	if s.Input.Now.Before(at) || s.Usage == nil || s.UsageState == board.UsageOff || !s.Usage.HeldSince.IsZero() {
		return unavailableReviewSource("usage")
	}
	if len(s.Usage.Fleet) == 0 {
		return unavailableReviewSource("usage")
	}
	for _, row := range s.Usage.Fleet {
		if row.Partial || row.WindowTo.Before(at) {
			return unavailableReviewSource("usage")
		}
	}
	for _, account := range s.Usage.Accounts {
		if account.Partial || account.Unlisted || !account.Listed {
			return unavailableReviewSource("usage")
		}
	}
	return nil
}

func unavailableReviewSource(source string) *ModelRefusal {
	return &ModelRefusal{"review_model_source_unavailable", source + " read is incomplete or does not cover the review; refresh the board and retry land"}
}
