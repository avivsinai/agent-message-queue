package board

import (
	"slices"
	"strings"
)

type projectDispatchPage struct {
	Set        *ProjectSet
	Ready      []dispatchItemView
	InProgress []dispatchItemView
	Seats      []dispatchSeatOption
}

type dispatchSeatOption struct {
	Session string
	Handle  string
	Label   string
}

type dispatchItemView struct {
	ID       string
	Title    string
	Summary  string
	Stage    string
	Assignee string
	Session  string
	PR       string
	PRLabel  string
}

type dispatchWorkCall struct {
	ViewID            string
	WriteToken        string
	OwnerSendMaxBytes int
	AnswerLimit       string
	Ready             []dispatchItemView
	InProgress        []dispatchItemView
	Seats             []dispatchSeatOption
}

func dispatchWorkArgs(viewID string, page projectDispatchPage, token string, maxBytes int, limit string) dispatchWorkCall {
	return dispatchWorkCall{
		ViewID:            viewID,
		WriteToken:        token,
		OwnerSendMaxBytes: maxBytes,
		AnswerLimit:       limit,
		Ready:             page.Ready,
		InProgress:        page.InProgress,
		Seats:             page.Seats,
	}
}

func buildProjectDispatchPage(m Model) projectDispatchPage {
	page := projectDispatchPage{
		Set:   projectPageFields(m.Projects),
		Seats: collectDispatchSeats(m),
	}
	cards := m.FlowCards()
	stageOrder := map[Stage][]string{}
	for _, st := range m.Flow {
		stageOrder[st.ID] = st.CardIDs
	}
	seen := map[string]bool{}
	appendCards := func(dst *[]dispatchItemView, stage Stage) {
		for _, cardID := range stageOrder[stage] {
			c, ok := cards[cardID]
			if !ok {
				continue
			}
			beadID := cardBeadID(c)
			if beadID == "" || seen[beadID] {
				continue
			}
			seen[beadID] = true
			title := cleanTitle(c.Title)
			if title == "" {
				title = beadID
			}
			prNum := cardPRNumber(c)
			prLabel := ""
			if prNum != "" {
				prLabel = "PR #" + prNum
			}
			*dst = append(*dst, dispatchItemView{
				ID:       beadID,
				Title:    title,
				Summary:  clean(c.Summary),
				Stage:    c.Stage.Title(),
				Assignee: cardAgentOwner(c),
				Session:  resolveCardDispatchSession(m, c, beadID),
				PR:       prNum,
				PRLabel:  prLabel,
			})
		}
	}
	appendCards(&page.Ready, StageReady)
	appendCards(&page.Ready, StageBacklog)
	appendCards(&page.InProgress, StageInProgress)
	appendCards(&page.InProgress, StageInReview)
	return page
}

func collectDispatchSeats(m Model) []dispatchSeatOption {
	type seatKey struct{ session, handle string }
	seen := map[seatKey]bool{}
	sessions := map[string]bool{}
	var raw []dispatchSeatOption
	add := func(session, handle string) {
		if handle == "" || handle == reservedHuman || !validHandle(handle) {
			return
		}
		if session != "" && !validHandle(session) {
			return
		}
		k := seatKey{session: session, handle: handle}
		if seen[k] {
			return
		}
		seen[k] = true
		sessions[session] = true
		raw = append(raw, dispatchSeatOption{Session: session, Handle: handle})
	}
	for _, rs := range m.Roster {
		for _, a := range rs.Agents {
			if !a.Human {
				add(rs.Session, a.Handle)
			}
		}
		for _, a := range rs.Quiet {
			if !a.Human {
				add(rs.Session, a.Handle)
			}
		}
	}
	if len(raw) == 0 {
		for _, st := range m.Stations {
			add(st.Session, st.Handle)
		}
	}
	multi := len(sessions) > 1
	for i := range raw {
		if !multi {
			raw[i].Label = raw[i].Handle
		} else if raw[i].Session == "" {
			raw[i].Label = raw[i].Handle + " (base)"
		} else {
			raw[i].Label = raw[i].Handle + " (" + raw[i].Session + ")"
		}
	}
	return raw
}

func cardBeadID(c Card) string {
	for _, ref := range c.Refs {
		if ref.Kind == RefBead && validDispatchItem(ref.ID) {
			return ref.ID
		}
	}
	return ""
}

func cardAgentOwner(c Card) string {
	for _, o := range c.Owners {
		if o.Kind == OwnerAgent && validHandle(o.Handle) {
			return o.Handle
		}
	}
	return ""
}

func cardPRNumber(c Card) string {
	for _, it := range c.Items {
		if it.Ref.Kind == RefForge && ForgeType(it) == ForgePullRequest {
			if _, num, ok := strings.Cut(it.Ref.ID, "#"); ok && validDispatchPR(num) {
				return num
			}
		}
	}
	return ""
}

func resolveCardDispatchSession(m Model, c Card, beadID string) string {
	workThread := DispatchThreadID(beadID)
	for _, group := range [][]Request{m.Requests.Recent, m.Requests.Older, m.Requests.Undated} {
		for _, req := range group {
			if !req.Open || req.Message.Kind != "todo" {
				continue
			}
			if req.Message.Thread == workThread {
				if req.Message.Session == "" || validHandle(req.Message.Session) {
					return req.Message.Session
				}
			}
			for _, task := range req.Tasks {
				if task.TaskID == beadID || task.TaskID == RefBead+":"+beadID {
					if req.Message.Session == "" || validHandle(req.Message.Session) {
						return req.Message.Session
					}
				}
			}
		}
	}
	for _, o := range c.Owners {
		if o.Kind == OwnerAgent && o.Session != "" && validHandle(o.Session) {
			return o.Session
		}
	}
	assignee := cardAgentOwner(c)
	if assignee != "" {
		var matches []string
		for _, rs := range m.Roster {
			for _, a := range append(slices.Clone(rs.Agents), rs.Quiet...) {
				if !a.Human && a.Handle == assignee && !slices.Contains(matches, rs.Session) {
					matches = append(matches, rs.Session)
				}
			}
		}
		if len(matches) == 1 && (matches[0] == "" || validHandle(matches[0])) {
			return matches[0]
		}
	}
	if len(m.Roster) == 1 && (m.Roster[0].Session == "" || validHandle(m.Roster[0].Session)) {
		return m.Roster[0].Session
	}
	return ""
}
