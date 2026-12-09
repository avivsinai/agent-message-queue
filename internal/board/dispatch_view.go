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
	ID           string
	Title        string
	Summary      string
	Stage        string
	Assignee     string
	Session      string
	SessionKnown bool
	MoveSeats    []dispatchSeatOption
	PR           string
	PRLabel      string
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
			sess, known := resolveCardDispatchSession(m, c, beadID)
			var moveSeats []dispatchSeatOption
			if known {
				moveSeats = seatsInSession(page.Seats, sess)
			}
			*dst = append(*dst, dispatchItemView{
				ID:           beadID,
				Title:        title,
				Summary:      clean(c.Summary),
				Stage:        c.Stage.Title(),
				Assignee:     cardAgentOwner(c),
				Session:      sess,
				SessionKnown: known,
				MoveSeats:    moveSeats,
				PR:           prNum,
				PRLabel:      prLabel,
			})
		}
	}
	appendCards(&page.Ready, StageReady)
	appendCards(&page.InProgress, StageInProgress)
	return page
}

func seatsInSession(seats []dispatchSeatOption, session string) []dispatchSeatOption {
	var out []dispatchSeatOption
	for _, s := range seats {
		if s.Session == session {
			out = append(out, dispatchSeatOption{
				Session: s.Session,
				Handle:  s.Handle,
				Label:   s.Handle,
			})
		}
	}
	return out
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

// resolveCardDispatchSession proves which local AMQ queue ("" for base root or
// a named session) owns an active assignment. Unknown or ambiguous routes
// return ok=false so the board never routes Move or Finish to the wrong queue.
func resolveCardDispatchSession(m Model, c Card, beadID string) (string, bool) {
	workThread := DispatchThreadID(beadID)
	var reqSessions []string
	recordSession := func(dst *[]string, s string) bool {
		if s != "" && !validHandle(s) {
			return false
		}
		if !slices.Contains(*dst, s) {
			*dst = append(*dst, s)
		}
		return true
	}
	for _, group := range [][]Request{m.Requests.Recent, m.Requests.Older, m.Requests.Undated} {
		for _, req := range group {
			if !req.Open || req.Message.Kind != "todo" {
				continue
			}
			matched := req.Message.Thread == workThread
			if !matched {
				for _, task := range req.Tasks {
					if task.TaskID == beadID || task.TaskID == RefBead+":"+beadID {
						matched = true
						break
					}
				}
			}
			if matched {
				if !recordSession(&reqSessions, req.Message.Session) {
					return "", false
				}
			}
		}
	}
	if len(reqSessions) == 1 {
		return reqSessions[0], true
	}
	if len(reqSessions) > 1 {
		return "", false
	}

	var ownerSessions []string
	for _, o := range c.Owners {
		if o.Kind == OwnerAgent && o.Session != "" {
			if !recordSession(&ownerSessions, o.Session) {
				return "", false
			}
		}
	}
	if len(ownerSessions) == 1 {
		return ownerSessions[0], true
	}
	if len(ownerSessions) > 1 {
		return "", false
	}

	assignee := cardAgentOwner(c)
	if assignee == "" {
		return "", false
	}
	var matches []string
	for _, rs := range m.Roster {
		for _, a := range append(slices.Clone(rs.Agents), rs.Quiet...) {
			if !a.Human && a.Handle == assignee {
				if !recordSession(&matches, rs.Session) {
					return "", false
				}
			}
		}
	}
	if len(m.Roster) == 0 {
		for _, st := range m.Stations {
			if st.Handle == assignee && st.Handle != reservedHuman {
				if !recordSession(&matches, st.Session) {
					return "", false
				}
			}
		}
	}
	if len(matches) == 1 {
		return matches[0], true
	}
	return "", false
}
