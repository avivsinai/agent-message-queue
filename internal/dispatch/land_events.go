package dispatch

import (
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// emitLandingEvents records typed task events for a verified merged PR. Land
// supplies a verified GO; finish may supply none and still records delivery.
// It is best-effort: the PR is already merged, so failed derived evidence must
// not fail completion. The assignment can still be open, because a seat other
// than its requester can finish it. Review is recorded only after delivery.
func (o *operation) emitLandingEvents(pr DispatchPR, reviews []approval) {
	if pr.Number == 0 || !format.IsValidCommitOID(pr.Commit) {
		return
	}
	repository := ""
	if repo, ok := boardcontract.GitHubRemoteRepo(pr.Origin); ok {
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
		if !pr.MergedAt.IsZero() {
			delivered["merged_at"] = pr.MergedAt.UTC().Format(time.RFC3339Nano)
		}
		if o.Result.Assignee != "" {
			delivered["seat"] = o.Result.Assignee
		}
		// Withhold the review until the delivery is durably recorded.
		haveDelivered = o.sendTaskEvent("delivered", delivered)
	}
	if !haveDelivered || haveReviewed || len(reviews) == 0 {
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

	reviewed := map[string]any{
		"event": "reviewed", "task": o.Item, "verdict": "pass", "round": o.reviewRound(),
		"reviewer": chosen.response.From, "false_done": false, "findings": []any{},
		"sha": pr.Commit,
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
		verdict, present, err := boardcontract.ParseReviewVerdict(entry.Context)
		if !present || err != nil || verdict.Verdict == boardcontract.ReviewVerdictTransferred {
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
// this exact merge commit are already recorded on any thread. It keys on
// the merge SHA so a retried land of the same PR+merge is idempotent while a
// re-land of a new head records a fresh pair. Only typed task evidence for this
// item counts: an unlabelled free-form context never suppresses emission.
func (o *operation) recordedLandingEvents(mergeSHA string) (delivered, reviewed bool) {
	for _, entry := range o.h.events {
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

// taskEvents keeps the typed events that carry the item's task label. A builder
// may report its delivery on another thread than the item thread.
func taskEvents(entries []thread.Entry, item string) []thread.Entry {
	var events []thread.Entry
	for _, entry := range entries {
		if entry.Context["event"] != nil && slices.Contains(entry.Labels, "task:"+item) {
			events = append(events, entry)
		}
	}
	return events
}

// sendTaskEvent emits a retro task event from the completing actor and reports
// whether it was durably recorded. A failure is not fatal to completion: the PR
// already committed, and a later land or finish can re-record derived evidence.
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
func deliverySize(pr DispatchPR) string {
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
