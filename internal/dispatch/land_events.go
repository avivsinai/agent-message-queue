package dispatch

import (
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

// emitLandingEvents records the typed delivered and reviewed task events for a
// verified land so the board retro joins CI and review without a hand-typed
// delivery event. It is best-effort: the PR is already merged and settled, so a
// failed retro event must not fail the land. Old readers ignore the new
// optional fields and new readers treat events without them as before.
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
		o.sendTaskEvent("delivered", delivered)
	}

	// round counts the review verdicts recorded against this item's PR across
	// all revisions, so the retro shows which review cycle the verified GO
	// belongs to. The reviewer is the seat whose GO the land verified, not the
	// landing actor. Only this item's verdicts count, never unrelated threads.
	round := 0
	for _, entry := range o.h.reviews {
		if entry.Kind != format.KindReviewResponse {
			continue
		}
		task, _, err := format.ParseTaskRef(entry.Context)
		if entry.Thread == o.Result.Thread || (err == nil && task == o.Item) {
			round++
		}
	}
	if round < 1 {
		round = 1
	}
	if !haveReviewed {
		reviewed := map[string]any{
			"event": "reviewed", "task": o.Item, "verdict": "pass", "round": round,
			"reviewer": chosen.response.From, "false_done": false, "findings": []any{},
			"sha": pr.Commit,
		}
		o.sendTaskEvent("reviewed", reviewed)
	}
}

// recordedLandingEvents reports which of the delivered and reviewed events for
// this exact merge commit are already recorded on the item thread. It keys on
// the merge SHA so a retried land of the same PR+merge is idempotent while a
// re-land of a new head records a fresh pair.
func (o *operation) recordedLandingEvents(mergeSHA string) (delivered, reviewed bool) {
	for _, entry := range o.h.messages {
		if entry.Context == nil {
			continue
		}
		event, _ := entry.Context["event"].(string)
		switch event {
		case "delivered":
			if sha, _ := entry.Context["sha"].(string); sha == mergeSHA {
				delivered = true
			}
		case "reviewed":
			if verdict, _ := entry.Context["verdict"].(string); verdict == "pass" {
				if sha, _ := entry.Context["sha"].(string); sha == mergeSHA {
					reviewed = true
				}
			}
		}
	}
	return delivered, reviewed
}

// sendTaskEvent emits a retro task event from the landing actor. A failure is
// deliberately dropped: the land already committed, and the retro is derived
// evidence that a later land or backfill can re-record.
func (o *operation) sendTaskEvent(event string, context map[string]any) {
	if o.Send == nil {
		return
	}
	_, _ = o.Send(o.Result.Thread, Message{
		To: o.Actor, Kind: format.KindStatus, Subject: o.Item,
		Label: "task:" + o.Item, Notify: format.NotifyPassive, Context: context,
	})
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
