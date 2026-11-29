package board

import (
	"fmt"
	"time"
)

// doorWithoutGo raises the one-way-door floor rule once per task: the card
// reached In review or Shipped and no answered question names it. The go
// for a one-way door is an answer to a question (design ruling 2); a task
// that ships without one needs the lead's eye, not the owner's queue.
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
				Text: fmt.Sprintf("%s is %s and cannot be undone, but no answered question gave the go: the lead confirms the owner agreed", cleanTitle(c.Title), stage.Title),
			})
		}
	}
	return problems
}

// answeredDoorQuestions is the set of task references an answered one-way
// question named, read off the obligations the thread reduction closed by
// the owner's answer. Check drops a door problem for exactly these.
func (s Snapshot) answeredDoorQuestions() map[string]bool {
	answered := map[string]bool{}
	cutoff := s.Input.Config.obligationCutoff(time.Now())
	for _, ns := range s.requestNamespaces() {
		for _, ob := range ns.obligations(s, cutoff) {
			if !ob.Closed || ob.ClosedBy == nil || ob.Owner.Handle != reservedHuman {
				continue
			}
			d, ok, _ := readDecision(s.Messages[ns.keys[ob.Opener.ID]])
			if !ok || !d.IsOneWayDoor() {
				continue
			}
			ref, ok := questionTaskRef(s.Messages[ns.keys[ob.Opener.ID]])
			if ok && ref != "" {
				answered[ref] = true
			}
		}
	}
	return answered
}
