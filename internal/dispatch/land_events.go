package dispatch

import (
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

// emitLandingEvents records the typed delivered and reviewed task events for a
// verified land so the board retro joins CI and review without a hand-typed
// delivery event. It is best-effort: the PR is already merged and settled, so a
// failed retro event must not fail the land. The review is recorded only once
// its delivery is recorded or sent, so a review never precedes its delivery.
// Old readers ignore the new optional fields and new readers treat events
// without them as before.
func (o *operation) emitLandingEvents(pr source.DispatchPR, reviews []approval) {
	if len(reviews) == 0 || pr.Number == 0 || !format.IsValidCommitOID(pr.Commit) {
		return
	}
	chosen := reviews[0]
	if o.Result.Landing != nil {
		for _, review := range reviews {
			if review.response.ID == o.Result.Landing.Review {
				chosen = review
				break
			}
		}
	}
	repository := ""
	if repo, ok := source.GitHubRemoteRepo(pr.Origin); ok {
		repository = strings.ToLower(repo)
	} else if canonicalLandingRepo(pr.Repo) {
		repository = pr.Repo
	}
	// Replay-safe: a retried land of an already-merged PR must not record a
	// second delivery/review pair. Skip each event already recorded for this
	// exact merge, so a partially lost pair is completed, not duplicated.
	haveDelivered, haveReviewed := o.recordedLandingEvents(pr.Commit)
	if !haveDelivered {
		delivered := map[string]any{
			"event": "delivered", "task": o.Item, "sha": pr.Commit, "size": deliverySize(pr),
			"pr": pr.Number, "head": pr.Head,
		}
		if repository != "" {
			delivered["repository"] = repository
		}
		// Withhold the review until the delivery is durably recorded.
		haveDelivered = o.sendTaskEvent("delivered", delivered)
	}
	if !haveDelivered || haveReviewed {
		return
	}

	reviewed := map[string]any{
		"event": "reviewed", "task": o.Item, "verdict": "pass", "round": o.reviewRound(),
		"reviewer": chosen.response.From, "false_done": false, "findings": []any{},
		"sha": pr.Commit,
	}
	// Record the actual final-GO approval time separately from this land-time
	// record, so the retro can show the approval-to-merge wait. The chosen
	// approval is the exact-head GO that authorized this merge; its message
	// timestamp is when the reviewer approved, before the merge and this record.
	if !chosen.response.RawTime.IsZero() {
		reviewed["approved_at"] = chosen.response.RawTime.UTC().Format(time.RFC3339Nano)
	}
	o.sendTaskEvent("reviewed", reviewed)
}

// reviewRound counts the review verdicts recorded against this item's PR across
// all revisions, so the retro shows which review cycle the verified GO belongs
// to. A verdict is bound to this item through its referenced review request
// (which carries the task_ref), through the item thread, or through its own
// task_ref; unrelated verdicts never count.
func (o *operation) reviewRound() int {
	// Index this item's review requests by ID so a P2P verdict that references
	// its request resolves to the item even though the verdict itself carries
	// only review_verdict and a ref.
	requests := map[string]bool{}
	for _, entry := range o.h.reviews {
		if entry.Kind != format.KindReviewRequest {
			continue
		}
		task, _, err := format.ParseTaskRef(entry.Context)
		if entry.Thread == o.Result.Thread || (err == nil && task == o.Item) {
			requests[entry.ID] = true
		}
	}
	round := 0
	for _, entry := range o.h.reviews {
		if entry.Kind != format.KindReviewResponse {
			continue
		}
		// Only an actual verdict advances the round; a linked note or a bare
		// acknowledgement with no review_verdict is not a review cycle. Never
		// infer a round from prose.
		verdict, present, err := format.ParseReviewVerdict(entry.Context)
		if !present || err != nil || verdict.Verdict == format.ReviewVerdictTransferred {
			continue
		}
		task, _, err := format.ParseTaskRef(entry.Context)
		switch {
		case entry.Thread == o.Result.Thread, err == nil && task == o.Item:
			round++
		case len(entry.Refs) > 0 && requests[entry.Refs[len(entry.Refs)-1]]:
			round++
		}
	}
	if round < 1 {
		round = 1
	}
	return round
}

// recordedLandingEvents reports which of the delivered and reviewed events for
// this exact merge commit are already recorded on the item thread. It keys on
// the merge SHA so a retried land of the same PR+merge is idempotent while a
// re-land of a new head records a fresh pair. Only typed task evidence for this
// item counts: an unlabelled free-form context never suppresses emission.
func (o *operation) recordedLandingEvents(mergeSHA string) (delivered, reviewed bool) {
	for _, entry := range o.h.messages {
		if entry.Context == nil || !hasTaskLabel(entry.Labels, o.Item) {
			continue
		}
		if task, _ := entry.Context["task"].(string); task != o.Item {
			continue
		}
		event, _ := entry.Context["event"].(string)
		switch event {
		case "delivered":
			if sha, _ := entry.Context["sha"].(string); format.CommitIDsEqual(sha, mergeSHA) {
				delivered = true
			}
		case "reviewed":
			if verdict, _ := entry.Context["verdict"].(string); verdict == "pass" {
				if sha, _ := entry.Context["sha"].(string); format.CommitIDsEqual(sha, mergeSHA) {
					reviewed = true
				}
			}
		}
	}
	return delivered, reviewed
}

func hasTaskLabel(labels []string, item string) bool {
	want := "task:" + item
	for _, label := range labels {
		if label == want {
			return true
		}
	}
	return false
}

// sendTaskEvent emits a retro task event from the landing actor and reports
// whether it was durably recorded. A failure is not fatal to the land: the PR
// already committed, and the retro is derived evidence a later land or backfill
// can re-record.
func (o *operation) sendTaskEvent(event string, context map[string]any) bool {
	if o.Send == nil {
		return false
	}
	id, err := o.Send(o.Result.Thread, Message{
		To: o.Actor, Kind: format.KindStatus, Subject: o.Item,
		Label: "task:" + o.Item, Notify: format.NotifyPassive, Context: context,
	})
	return err == nil && id != ""
}

// deliverySize buckets the PR's changed-line count: S under 50, M under 300,
// L at 300 or more, matching the message-format delivery-size contract.
func deliverySize(pr source.DispatchPR) string {
	changed := pr.Additions + pr.Deletions
	switch {
	case changed >= 300:
		return "L"
	case changed >= 50:
		return "M"
	default:
		return "S"
	}
}

// canonicalLandingRepo reports whether repo is already a lowercase owner/repo
// slug the retro CI index can join on.
func canonicalLandingRepo(repo string) bool {
	parts := strings.Split(repo, "/")
	return len(parts) == 2 && parts[0] != "" && parts[1] != "" && repo == strings.ToLower(repo)
}
