package board

import (
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// retroApprovalEvidence is the actual final-GO approval for one delivery,
// sourced from a typed AMQ review_verdict GO rather than the landing record.
// Created is the typed review_response's real creation time.
type retroApprovalEvidence struct {
	commit   string
	reviewer string
	created  time.Time
	response string
}

// retroApprovalKey joins a delivery to its typed GO by task, namespace,
// reviewer and the delivery's exact pre-merge head.
type retroApprovalKey struct {
	namespace string
	task      string
	reviewer  string
	head      string
}

// retroApprovalIndex collects typed final-GO verdicts from review_response
// messages, separate from the counted model events. Each entry is a verified
// structured review_verdict GO bound to its opener's exact handoff.commit,
// reusing resolveRecipientVerdict so a legacy prose GO never qualifies.
type retroApprovalIndex struct {
	// byKey maps a join key to the distinct typed GO responses that match it.
	// More than one distinct response means ambiguous evidence.
	byKey map[retroApprovalKey][]retroApprovalEvidence
}

// newRetroApprovalIndex scans review_request openers and their scoped direct
// replies for valid typed GO verdicts. The opener's exact handoff.commit is the
// pre-merge head the GO approves; task and namespace come from the bound
// request. Evidence is kept separate from the retro's counted model events.
func newRetroApprovalIndex(s Snapshot) *retroApprovalIndex {
	idx := &retroApprovalIndex{byKey: map[retroApprovalKey][]retroApprovalEvidence{}}
	x := newRequestIndex(s)
	for key, m := range s.Messages {
		if m.Kind != format.KindReviewRequest {
			continue
		}
		openerCommit, hasCommit, commitErr := format.ParseHandoffCommit(m.Context)
		if commitErr != nil || !hasCommit {
			continue
		}
		tasks := x.tasks[key]
		if len(tasks) == 0 {
			continue
		}
		var sender *Participant
		if p, ok := x.senderOf(m); ok {
			sender = &p
		}
		seen := map[string]bool{}
		for _, handle := range m.To {
			if handle == "" || seen[handle] {
				continue
			}
			seen[handle] = true
			session, scoped := x.recipientOf(m, handle)
			if !scoped {
				continue
			}
			rec := RequestRecipient{Handle: handle, Scoped: scoped, Session: session}
			rec.DirectReplies = x.directReplies(m, rec.participant())
			v := x.resolveRecipientVerdict(m, sender, rec)
			if v == nil || v.Verdict != format.ReviewVerdictGo {
				continue
			}
			if v.Created.IsZero() {
				continue
			}
			for _, t := range tasks {
				if t.TaskID == "" {
					continue
				}
				k := retroApprovalKey{
					namespace: m.Namespace,
					task:      t.TaskID,
					reviewer:  v.Seat.Handle,
					head:      openerCommit,
				}
				idx.byKey[k] = append(idx.byKey[k], retroApprovalEvidence{
					commit:   v.Commit,
					reviewer: v.Seat.Handle,
					created:  v.Created,
					response: v.ResponseID,
				})
			}
		}
	}
	return idx
}

// approvalFor returns the actual final-GO approval time for a delivery, or nil
// when the evidence is missing, conflicting, ambiguous, or after the land-time
// record. The delivery's exact pre-merge head and selected reviewer must match
// a unique typed GO. Delivery or merge time is never used as the approval.
func (idx *retroApprovalIndex) approvalFor(namespace, task, reviewer, head string, reviewedAt time.Time) *time.Time {
	if idx == nil || head == "" || reviewer == "" {
		return nil
	}
	matches := idx.byKey[retroApprovalKey{namespace: namespace, task: task, reviewer: reviewer, head: head}]
	if len(matches) == 0 {
		return nil
	}
	// Conflicting distinct GO timestamps for the same key are ambiguous.
	var latest time.Time
	for _, m := range matches {
		if !latest.IsZero() && !m.created.Equal(latest) {
			return nil
		}
		latest = m.created
	}
	// Post-record proof never surfaces; the duration is never negative.
	if latest.IsZero() || latest.After(reviewedAt) {
		return nil
	}
	at := latest
	return &at
}
