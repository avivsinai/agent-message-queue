package board

import (
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// doorWithoutGo raises the one-way-door floor rule once per task: the card
// reached In review or Shipped and no answered question names it. The go
// for a one-way door is an answer to a question; a task that ships without
// one needs the lead's eye, not the owner's queue.
func doorWithoutGo(m Model) []Problem {
	var problems []Problem
	cards := m.FlowCards()
	for _, stage := range m.Flow {
		if stage.ID != StageInReview && stage.ID != StageShipped {
			continue
		}
		for _, id := range stage.CardIDs {
			c, ok := cards[id]
			if !ok || cardDoor(c) != DoorOneWay {
				continue
			}
			ref := cardTaskRef(c)
			if ref == "" || m.AnsweredDoors[ref] {
				continue
			}
			handle, session := "", ""
			if len(c.Owners) > 0 {
				handle, session = c.Owners[0].Handle, c.Owners[0].Session
			}
			problems = append(problems, Problem{
				Kind: ProblemDoorWithoutGo, CardID: c.ID, Handle: handle, Session: session,
				ambiguousSession: len(c.Owners) > 0 && ownerSessionUnresolved(m, c.Owners[0]),
				Text:             fmt.Sprintf("%s is %s and cannot be undone, but no answered question gave the go: the lead confirms the owner agreed", cleanTitle(c.Title), stage.Title),
			})
		}
	}
	return problems
}

// recordAnsweredDoor records a task reference named by an answered one-way
// question: only an obligation closed by the owner handle itself counts. A
// requester that withdraws or settles its own question closed no door; the go
// is the owner's word, so its absence stays a floor problem. Reduction's cutoff
// only marks open obligations expired and never changes Closed or ClosedBy, so
// projectAsksAndDoors collects answered doors during the single obligation pass
// without a second requestNamespaces build.
func (s Snapshot) recordAnsweredDoor(answered map[string]bool, key string, ob *thread.Obligation) {
	if !ob.Closed || ob.ClosedBy == nil || ob.Owner.Handle != reservedHuman {
		return
	}
	if ob.ClosedBy.From != reservedHuman {
		return
	}
	d, ok, _ := s.messageDecision(key)
	if !ok || !d.IsOneWayDoor() {
		return
	}
	ref, ok := questionTaskRef(s.Messages[key])
	if ok && ref != "" {
		answered[ref] = true
	}
}

// answeredDoorRef returns the task ref of an answered one-way-door question
// given its verified opener message and closed obligation.
func answeredDoorRef(m Message, ob *thread.Obligation) (string, bool) {
	if !ob.Closed || ob.ClosedBy == nil || ob.Owner.Handle != reservedHuman || ob.ClosedBy.From != reservedHuman {
		return "", false
	}
	d, ok, _ := readDecision(m)
	if !ok || !d.IsOneWayDoor() {
		return "", false
	}
	ref, ok := questionTaskRef(m)
	if !ok || ref == "" {
		return "", false
	}
	return ref, true
}
