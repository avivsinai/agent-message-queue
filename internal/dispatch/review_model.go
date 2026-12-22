package dispatch

import (
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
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
	events := make([]boardcontract.ReviewModelEvent, 0, len(reviews)*2)
	for _, review := range reviews {
		events = append(events,
			boardcontract.ReviewModelEvent{Session: o.Root.Session, Handle: review.handoff.From, At: review.handoff.RawTime},
			boardcontract.ReviewModelEvent{Session: o.Root.Session, Handle: review.response.From, At: review.response.RawTime},
		)
	}
	resp, err := o.LoadReviewModels(events)
	if err != nil {
		return "", err
	}
	if resp == nil {
		return reviews[0].response.ID, nil
	}
	if len(resp.Events) != len(events) {
		return "", &ModelRefusal{"review_model_source_unavailable", "board model evidence count does not match requested reviews; refresh the board and retry land"}
	}
	var first *ModelRefusal
	for i, review := range reviews {
		refusal := compareReviewModels(*resp, o.Root.Session, review, [2]boardcontract.ReviewModelResult{resp.Events[2*i], resp.Events[2*i+1]})
		if refusal == nil {
			return review.response.ID, nil
		}
		if first == nil || refusal.Reason == "review_model_source_unavailable" {
			first = refusal
		}
	}
	return "", first
}

func compareReviewModels(resp boardcontract.ReviewModelsResponse, session string, review approval, models [2]boardcontract.ReviewModelResult) *ModelRefusal {
	if review.handoff.ID == "" {
		return &ModelRefusal{"review_model_unknown", "missing exact-head builder handoff; request a bound review"}
	}
	if refusal := reviewSourceCoverage(resp, review.response.RawTime); refusal != nil {
		return refusal
	}
	var ids [2]string
	for i, event := range []thread.Entry{review.handoff, review.response} {
		model := models[i]
		if model.Status != boardcontract.ModelConfirmed {
			if model.Reason == "team_record_unavailable" || model.Reason == "team_record_unreadable" {
				return &ModelRefusal{"review_model_source_unavailable", fmt.Sprintf("team record for %s/%s unavailable; restore it and retry land", session, event.From)}
			}
			return &ModelRefusal{"review_model_unknown", fmt.Sprintf("%s/%s at %s: %s %s; obtain confirmed seat evidence or request a new review", session, event.From, event.Created, model.Status, model.Reason)}
		}
		ids[i] = model.Model
	}
	if boardcontract.SameModel(ids[0], ids[1]) {
		return &ModelRefusal{"review_model_same", fmt.Sprintf("%s and %s used %s; obtain a different-model GO", review.handoff.From, review.response.From, ids[0])}
	}
	return nil
}

// A landing decision can use a published read only if it covers the GO.
// The usage reader drops model transitions for the whole pass on any partial account.
func reviewSourceCoverage(resp boardcontract.ReviewModelsResponse, at time.Time) *ModelRefusal {
	if !resp.AMQComplete || resp.AMQObservedAt.Before(at) {
		return unavailableReviewSource("AMQ")
	}
	if !resp.UsageReady || resp.SnapshotNow.Before(at) || resp.UsageWindowMin.Before(at) {
		return unavailableReviewSource("usage")
	}
	return nil
}

func unavailableReviewSource(source string) *ModelRefusal {
	return &ModelRefusal{"review_model_source_unavailable", source + " read is incomplete or does not cover the review; refresh the board and retry land"}
}
