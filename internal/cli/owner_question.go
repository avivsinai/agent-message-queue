package cli

import (
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// States of a question to the owner.
const (
	ownerQuestionWaiting  = "waiting"
	ownerQuestionAnswered = "answered"
	ownerQuestionRefused  = "refused"
	ownerQuestionExpired  = "expired"
)

// ownerQuestion tells the asking agent where its question to the owner stands.
type ownerQuestion struct {
	// OneWay is absent when the question's decision block is not valid.
	OneWay *bool  `json:"one_way,omitempty"`
	State  string `json:"state"`
	// AnswerOn lists the surfaces known to accept an answer now. The board is
	// never listed: only a running board knows whether it can accept one.
	AnswerOn []string `json:"answer_on,omitempty"`
}

// ownerQuestionOf returns the state of a question to the owner, or nil for
// another request and for a question that the owner did not close.
func ownerQuestionOf(ob *thread.Obligation) *ownerQuestion {
	if ob.Opener.Kind != format.KindQuestion || ob.Owner.Handle != thread.HumanHandle || ob.Owner.Project != "" {
		return nil
	}
	q := &ownerQuestion{State: ownerQuestionWaiting}
	switch {
	case ob.Closed && (ob.ClosedBy == nil || ob.ClosedBy.From != thread.HumanHandle):
		return nil
	case ob.Closed && ownerRefused(ob.ClosedBy):
		q.State = ownerQuestionRefused
	case ob.Closed:
		q.State = ownerQuestionAnswered
	case ob.Expired:
		q.State = ownerQuestionExpired
	}
	if decision, _, err := format.ParseDecision(ob.Opener.Context); err == nil && ob.Opener.ContextError == "" {
		oneWay := decision.IsOneWayDoor()
		q.OneWay = &oneWay
	}
	return q
}

// ownerRefused reports whether the owner closed the question without an
// answer: a declined review audit, or a settlement that names no chat answer.
func ownerRefused(closer *thread.Entry) bool {
	if slices.Contains(closer.Labels, boardcontract.OwnerAuditDeclinedLabel) {
		return true
	}
	if _, settled := thread.OwnerWithdrawalFrom(closer); !settled {
		return false
	}
	_, inChat := thread.ChatSettlementID(closer)
	return !inChat
}

// ownerChatSeats returns the seats whose owner questions amq-remote posts in
// a chat channel: a connected mailbox binding that has not ended.
func ownerChatSeats(roots []thread.ScanRoot, open []*thread.Obligation) map[thread.Participant]bool {
	if !slices.ContainsFunc(open, func(ob *thread.Obligation) bool { return ownerQuestionOf(ob) != nil }) {
		return nil
	}
	bindings, err := binding.List()
	if err != nil {
		return nil
	}
	seats := map[thread.Participant]bool{}
	for _, bound := range bindings {
		if !bound.Mailbox() || bound.Removed != "" {
			continue
		}
		for _, root := range roots {
			if !binding.SameRoot(bound.Root, root.Root) {
				continue
			}
			if state, _ := bound.Liveness(); state != binding.Ended {
				seats[thread.Participant{Session: root.Session, Handle: bound.Handle}] = true
			}
		}
	}
	return seats
}
