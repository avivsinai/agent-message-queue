package board

import (
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type projectDispatchPage struct {
	Ready      []dispatchItemView
	InProgress []dispatchItemView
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
	Expect            string
	Reopen            bool
	AssignSeats       []dispatchSeatOption
	SessionKnown      bool
	AllowFinish       bool
	MoveNotice        string
	MoveReason        string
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
}

func dispatchWorkArgs(viewID string, page projectDispatchPage, token string, maxBytes int, limit string) dispatchWorkCall {
	return dispatchWorkCall{
		ViewID:            viewID,
		WriteToken:        token,
		OwnerSendMaxBytes: maxBytes,
		AnswerLimit:       limit,
		Ready:             page.Ready,
		InProgress:        page.InProgress,
	}
}

func buildProjectDispatchPage(m Model) projectDispatchPage {
	var page projectDispatchPage
	seats := collectDispatchSeats(m)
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
			state := resolveCardDispatch(m, beadID)
			assignee := cardAgentOwner(c)
			if state.assignee != "" {
				assignee = state.assignee
			}
			assignSeats := seats
			if len(state.closedSessions) > 0 {
				// Reopen where the board saw the closed assignment.
				assignSeats = nil
				for _, seat := range seats {
					if slices.Contains(state.closedSessions, seat.Session) {
						assignSeats = append(assignSeats, seat)
					}
				}
			}
			var moveSeats []dispatchSeatOption
			if state.known {
				if state.resumeTarget != "" {
					moveSeats = seatOptionForHandle(seats, state.session, state.resumeTarget)
					if len(moveSeats) == 0 {
						state.known = false
						state.allowFinish = false
						state.moveNotice = ""
						state.reason = "Incomplete move: destination seat " + state.resumeTarget + " is not in this session's roster; complete amq dispatch move from the item's session."
					}
				} else {
					moveSeats = moveSeatsForSession(seats, state.session, assignee)
				}
			}
			*dst = append(*dst, dispatchItemView{
				ID:                beadID,
				Title:             title,
				Summary:           clean(c.Summary),
				Stage:             c.Stage.Title(),
				Assignee:          assignee,
				Session:           state.session,
				Expect:            state.expect,
				Reopen:            len(state.closedSessions) > 0,
				AssignSeats:       assignSeats,
				SessionKnown:      state.known,
				AllowFinish:       state.allowFinish,
				MoveNotice:        state.moveNotice,
				MoveReason:        state.moveReason,
				UnavailableReason: state.reason,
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

func seatOptionForHandle(seats []dispatchSeatOption, session, handle string) []dispatchSeatOption {
	for _, s := range seats {
		if s.Session == session && s.Handle == handle {
			return []dispatchSeatOption{{Session: s.Session, Handle: s.Handle, Label: s.Handle}}
		}
	}
	return nil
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

type cardDispatchState struct {
	session        string
	expect         string
	closedSessions []string
	assignee       string
	resumeTarget   string
	moveNotice     string
	moveReason     string
	reason         string
	allowFinish    bool
	known          bool
}

type openDispatchAssignment struct {
	req      Request
	session  string
	assignee string
}

// resolveCardDispatch proves which local AMQ queue ("" for base root or a
// named session) holds the open deterministic work/<hash> assignment for
// beadID, and which board actions that state actually permits. Matching
// internal/dispatch's authority rules, it requires an exact context.task_ref
// match, a single scoped local recipient, and a local sender in that same
// session with no cross-project or cross-session copies. When two open
// assignments exist in the same session (an incomplete move), Finish is
// withheld and Move is offered only for a provable successor target.
func resolveCardDispatch(m Model, beadID string) cardDispatchState {
	workThread := DispatchThreadID(beadID)
	var open []openDispatchAssignment
	var reqSessions, closedSessions []string
	for _, group := range [][]Request{m.Requests.Recent, m.Requests.Older, m.Requests.Undated} {
		for _, req := range group {
			if req.Message.Kind != format.KindTodo || req.Message.Thread != workThread {
				continue
			}
			sess, to, valid := localDispatchAssignment(req, beadID)
			if !req.Open {
				if valid && req.ObligationState == ObligationClosed && !slices.Contains(closedSessions, sess) {
					closedSessions = append(closedSessions, sess)
				}
				continue
			}
			if !valid || !validMessageID(req.Message.ID) {
				return cardDispatchState{reason: "Cannot verify the local assignment and its opener. Run amq dispatch from the item's session."}
			}
			open = append(open, openDispatchAssignment{req: req, session: sess, assignee: to})
			if !slices.Contains(reqSessions, sess) {
				reqSessions = append(reqSessions, sess)
			}
		}
	}
	if len(open) == 0 {
		return cardDispatchState{closedSessions: closedSessions, reason: "No open local dispatch assignment in the snapshot; run amq dispatch from the item's session."}
	}
	if len(reqSessions) > 1 {
		return cardDispatchState{reason: "Assignment spans multiple sessions; run amq dispatch from the item's session."}
	}
	sess := reqSessions[0]
	if len(open) == 1 {
		return cardDispatchState{session: sess, assignee: open[0].assignee, expect: open[0].req.Message.ID, allowFinish: true, known: true}
	}
	if len(open) == 2 && open[0].assignee != open[1].assignee {
		if state := incompleteMoveState(open[0], open[1]); state.known {
			return state
		}
	}
	return cardDispatchState{reason: "Incomplete move: multiple open assignments exist in this session; complete amq dispatch move from the item's session."}
}

func incompleteMoveState(old, next openDispatchAssignment) cardDispatchState {
	a := obligationEntry(old.req.Message, "")
	b := obligationEntry(next.req.Message, "")
	if !thread.ValidSuccessor(&a, &b) {
		if !thread.ValidSuccessor(&b, &a) {
			return cardDispatchState{}
		}
		old, next = next, old
	}
	ctx := next.req.Message.Context
	if predecessor, present := ctx[format.DispatchPredecessor]; present && predecessor != old.req.Message.ID {
		return cardDispatchState{}
	}
	reason, _ := ctx[boardcontract.DispatchMoveReason].(string)
	if !validDispatchReason(reason) {
		reason = ""
	}
	return cardDispatchState{
		session:      old.session,
		expect:       old.req.Message.ID,
		resumeTarget: next.assignee,
		moveNotice:   "Incomplete move: complete the move to " + next.assignee + " before finishing or moving elsewhere.",
		moveReason:   reason,
		known:        true,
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
