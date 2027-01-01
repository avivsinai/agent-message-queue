package board

import (
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

// retroApprovalEvidence is one typed verdict response bound to an opener's
// exact pre-merge head. It carries the verdict so a later changes_requested on
// the same head conflicts with an earlier GO instead of being discarded.
type retroApprovalEvidence struct {
	requestID   string
	reviewer    string
	verdict     string
	created     time.Time
	requestedAt time.Time
	root        string
	session     string
	response    string
}

// retroApprovalKey joins a delivery to its typed verdicts by task ref,
// namespace and pre-merge head. The task ref is the opener's task_ref string —
// the same label the delivery event carries — so an internal task ID that
// differs from its alias still matches.
type retroApprovalKey struct {
	namespace string
	taskRef   string
	head      string
}

// retroApprovalIndex collects typed verdict responses from review_response
// messages, separate from the counted model events. Each entry is a structured
// review_verdict bound to its opener's exact handoff.commit, reusing
// resolveRecipientVerdict so a legacy prose verdict never qualifies.
type retroApprovalIndex struct {
	byKey map[retroApprovalKey][]retroApprovalEvidence
}

// newRetroApprovalIndex scans review_request openers and their scoped direct
// replies for valid typed verdicts. The opener's exact handoff.commit is the
// pre-merge head the verdict binds to; the task ref is the opener's task_ref
// string in the opener's namespace. An opener whose task_ref resolves to zero
// or more than one internal task is ambiguous and contributes no evidence.
func newRetroApprovalIndex(s Snapshot) *retroApprovalIndex {
	idx := &retroApprovalIndex{byKey: map[retroApprovalKey][]retroApprovalEvidence{}}
	x := newRequestIndex(s)
	for key, m := range s.Messages {
		if m.Kind != format.KindReviewRequest {
			continue
		}
		openerCommit, hasCommit, commitErr := boardcontract.ParseHandoffCommit(m.Context)
		if commitErr != nil || !hasCommit {
			continue
		}
		taskRef, ok, refErr := format.ParseTaskRef(m.Context)
		if refErr != nil || !ok || taskRef == "" {
			continue
		}
		// The opener must carry a context.task_ref binding, and all bindings on
		// the opener must resolve to exactly one distinct internal task. An
		// attachment to an unrelated task without a context.task_ref binding is
		// not evidence; a same-task attachment alongside the context binding
		// does not disqualify it. Zero or several distinct tasks is ambiguous.
		if !retroUniqueContextTask(x.tasks[key]) {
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
			if v == nil || v.ResponseID == "" || v.Created.IsZero() {
				continue
			}
			k := retroApprovalKey{namespace: m.Namespace, taskRef: taskRef, head: openerCommit}
			requestedAt, _ := time.Parse(time.RFC3339Nano, m.Created)
			idx.byKey[k] = append(idx.byKey[k], retroApprovalEvidence{
				requestID:   m.ID,
				reviewer:    v.Seat.Handle,
				verdict:     v.Verdict,
				created:     v.Created,
				requestedAt: requestedAt,
				root:        modelMessageRoot(m),
				session:     v.Seat.Session,
				response:    v.ResponseID,
			})
		}
	}
	return idx
}

// retroUniqueContextTask reports whether an opener's task bindings carry a
// context.task_ref binding and resolve to exactly one distinct internal task.
// Owner attachments and adopted suggestions to that same task are fine; an
// attachment to an unrelated task without a context.task_ref binding, or any
// ambiguity about the distinct task, disqualifies the opener.
func retroUniqueContextTask(bindings []RequestTask) bool {
	hasContext := false
	distinct := map[string]bool{}
	for _, b := range bindings {
		if b.Binding == "context.task_ref" {
			hasContext = true
		}
		if b.TaskID != "" {
			distinct[b.TaskID] = true
		}
	}
	return hasContext && len(distinct) == 1
}

// changesRequested counts distinct requests whose selected typed response
// requests changes in this delivery's review window (after, through]. A zero
// after leaves the first delivery unbounded below.
func (idx *retroApprovalIndex) changesRequested(namespace, taskRef string, after, through time.Time) int {
	if idx == nil || taskRef == "" {
		return 0
	}
	requests := map[string]bool{}
	for key, evidence := range idx.byKey {
		if key.namespace != namespace || key.taskRef != taskRef {
			continue
		}
		for _, response := range evidence {
			if response.verdict == boardcontract.ReviewVerdictChangesRequested && !response.created.IsZero() &&
				(after.IsZero() || response.created.After(after)) && !response.created.After(through) {
				requests[response.requestID] = true
			}
		}
	}
	return len(requests)
}

// approvalFor returns the actual final-GO approval time for a delivery, or nil
// when the evidence is missing, conflicting, ambiguous, or after the land-time
// record. Exactly one distinct GO response must match the delivery's task ref,
// namespace, reviewer and exact pre-merge head; any changes_requested on the
// same head, or more than one distinct GO response, is ambiguous. Delivery or
// merge time is never used as the approval.
func (idx *retroApprovalIndex) approvalFor(namespace, taskRef, reviewer, head string, reviewedAt time.Time) *time.Time {
	if idx == nil || head == "" || reviewer == "" || taskRef == "" {
		return nil
	}
	var matches []retroApprovalEvidence
	for _, evidence := range idx.byKey[retroApprovalKey{namespace: namespace, taskRef: taskRef, head: head}] {
		if evidence.reviewer == reviewer {
			matches = append(matches, evidence)
		}
	}
	if len(matches) == 0 {
		return nil
	}
	// A single distinct GO response is the only unambiguous approval. Any
	// conflicting verdict or a second distinct response stays null.
	if len(matches) != 1 {
		return nil
	}
	only := matches[0]
	if only.verdict != boardcontract.ReviewVerdictGo {
		return nil
	}
	// Post-record proof never surfaces; the duration is never negative.
	if only.created.IsZero() || only.created.After(reviewedAt) {
		return nil
	}
	at := only.created
	return &at
}
