package board

import (
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/format"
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
	ID                string
	Title             string
	Summary           string
	Stage             string
	Assignee          string
	Session           string
	SessionKnown      bool
	UnavailableReason string
	MoveSeats         []dispatchSeatOption
	PR                string
	PRLabel           string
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
			sess, activeAssignee, unavailableReason, known := resolveCardDispatchSession(m, beadID)
			assignee := cardAgentOwner(c)
			if activeAssignee != "" {
				assignee = activeAssignee
			}
			var moveSeats []dispatchSeatOption
			if known {
				moveSeats = moveSeatsForSession(page.Seats, sess, assignee)
			}
			*dst = append(*dst, dispatchItemView{
				ID:                beadID,
				Title:             title,
				Summary:           clean(c.Summary),
				Stage:             c.Stage.Title(),
				Assignee:          assignee,
				Session:           sess,
				SessionKnown:      known,
				UnavailableReason: unavailableReason,
				MoveSeats:         moveSeats,
				PR:                prNum,
				PRLabel:           prLabel,
			})
		}
	}
	appendCards(&page.Ready, StageReady)
	appendCards(&page.InProgress, StageInProgress)
	return page
}

func moveSeatsForSession(seats []dispatchSeatOption, session, currentAssignee string) []dispatchSeatOption {
	var out []dispatchSeatOption
	for _, s := range seats {
		if s.Session == session && s.Handle != currentAssignee {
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
// a named session) holds the open deterministic work/<hash> assignment for
// beadID. Matching internal/dispatch's authority rules, it requires an exact
// context.task_ref match, a single scoped local recipient, and a local sender
// in that same session with no cross-project or cross-session copies.
func resolveCardDispatchSession(m Model, beadID string) (session, assignee, reason string, ok bool) {
	workThread := DispatchThreadID(beadID)
	var reqSessions []string
	var assignees []string
	for _, group := range [][]Request{m.Requests.Recent, m.Requests.Older, m.Requests.Undated} {
		for _, req := range group {
			if !req.Open || req.Message.Kind != format.KindTodo || req.Message.Thread != workThread {
				continue
			}
			sess, to, valid := localDispatchAssignment(req, beadID)
			if !valid {
				return "", "", "Assignment is not a single-session local dispatch; run amq dispatch from the item's session.", false
			}
			if !slices.Contains(reqSessions, sess) {
				reqSessions = append(reqSessions, sess)
			}
			if !slices.Contains(assignees, to) {
				assignees = append(assignees, to)
			}
		}
	}
	switch len(reqSessions) {
	case 0:
		return "", "", "No open local dispatch assignment in the snapshot; run amq dispatch from the item's session.", false
	case 1:
		active := ""
		if len(assignees) == 1 {
			active = assignees[0]
		}
		return reqSessions[0], active, "", true
	default:
		return "", "", "Assignment spans multiple sessions; run amq dispatch from the item's session.", false
	}
}

func localDispatchAssignment(req Request, beadID string) (string, string, bool) {
	msg := req.Message
	if msg.ContextError != "" || msg.FromProject != "" || msg.ReplyProject != "" || msg.ReplyTo != "" {
		return "", "", false
	}
	ref, ok, err := format.ParseTaskRef(msg.Context)
	if err != nil || !ok || ref != beadID {
		return "", "", false
	}
	if len(msg.To) != 1 || len(req.Recipients) != 1 {
		return "", "", false
	}
	recipient := req.Recipients[0]
	if !recipient.Scoped || recipient.Handle != msg.To[0] {
		return "", "", false
	}
	if req.Sender == nil || req.Sender.Project != "" {
		return "", "", false
	}
	session := req.Sender.Session
	if session != "" && !validHandle(session) {
		return "", "", false
	}
	if recipient.Session != session || msg.Session != session {
		return "", "", false
	}
	for _, cp := range msg.Copies {
		if cp.Session != session {
			return "", "", false
		}
	}
	return session, recipient.Handle, true
}
