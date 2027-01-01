package board

import (
	"slices"
	"strings"
	"time"
)

// TeamListRow is the HTML-only flat projection of the existing Team chart and
// Station facts. It deliberately stays out of the machine Team view.
type TeamListRow struct {
	ID                    string
	Session, Handle       string
	Team                  string
	Model, Harness        string
	State, StateWord, Why string
	Doing                 string
	LastActivity, LastAt  string
	Groups                string
	WaitingCount          int
	Coordinator, Lead     bool
	PanelID               string
	// Node is the seat's chart node. A seat on no team has one too, with
	// what it waits on the owner for, so its panel lists that.
	Node TeamOrgNode
	// NoTeam marks a station outside every team, and NoChart a station of
	// a team that has no chart. The chart has no card for either, so the
	// row has its own side panel: it names the session, its unread mail and
	// the message command and, when the seat has a doorbell state, the wake
	// check to copy.
	NoTeam, NoChart bool
	SessionName     string
	// Repeated marks a handle that more than one row has. Such a row names
	// its session.
	Repeated  bool
	WakeCheck *Action
	// UnreadMail is the seat's unread mail in the chart panel's words;
	// HasUnread is true when counted mail waits.
	UnreadMail string
	HasUnread  bool
	Message    *Action
	// OwnerSend marks a base-root seat the live page can message with a form.
	OwnerSend bool
	// Old marks an agent last seen 7 days ago or more that nothing waits on:
	// it does not wait for the owner, needs no look, and has no task and no
	// unread mail. The List folds these rows into one line.
	Old bool
}

// OffChart says that the chart has no card for the row.
func (row TeamListRow) OffChart() bool { return row.NoTeam || row.NoChart }

// TeamID is the page anchor of the row's team.
func (row TeamListRow) TeamID() string { return teamSessionID(row.Session) }

const teamListOldAfter = 7 * 24 * time.Hour

// OldListRows are the List rows that fold into one line.
func (page TeamViewPage) OldListRows() []TeamListRow {
	var old []TeamListRow
	for _, row := range page.ListRows {
		if row.Old {
			old = append(old, row)
		}
	}
	return old
}

type TeamListFilter struct {
	Kind, Label string
	Count       int
}

// buildTeamListRows reads cards, m.FlowCards() built once by the caller.
// Without a chart the list still names every seat on no team.
func buildTeamListRows(m Model, org *TeamOrgPage, cards map[string]Card) ([]TeamListRow, []TeamListFilter) {
	if org == nil {
		org = &TeamOrgPage{}
	}
	stations := make(map[teamOrgSeatKey]Station, len(m.Stations))
	for _, station := range m.Stations {
		stations[teamOrgSeatKey{session: station.Session, handle: station.Handle}] = station
	}
	seats := map[teamOrgSeatKey]RosterAgent{}
	for _, group := range m.Roster {
		for _, seat := range append(append([]RosterAgent{}, group.Agents...), group.Quiet...) {
			seats[teamOrgSeatKey{session: seat.Session, handle: seat.Handle}] = seat
		}
	}
	org.old = map[teamOrgSeatKey]bool{}
	seen := map[teamOrgSeatKey]bool{}
	var rows []TeamListRow
	markOld := func(row *TeamListRow, station Station) {
		key := teamOrgSeatKey{session: row.Session, handle: row.Handle}
		row.Old = false
		delete(org.old, key)
		busy := len(station.Now) > 0 || len(station.NotCounted) > 0 || station.Counted && station.Unread > 0 || row.HasUnread
		if busy || row.Node.Chip() == "waits" || teamOrgChip(string(station.State)) == "look" {
			return
		}
		old := false
		if station.LastActivity.IsZero() {
			seat := seats[key]
			old = (station.State == StationOff || station.State == StationNotMeasured || station.State == "") && seat.Role == "" && station.Role == "" && row.Node.Model == ""
		} else {
			old = m.GeneratedAt.Sub(station.LastActivity) >= teamListOldAfter
		}
		row.Old = old
		if old {
			org.old[key] = true
		}
	}
	add := func(node TeamOrgNode, teamName string, coordinator, lead bool) {
		key := teamOrgSeatKey{session: node.Session, handle: node.Handle}
		if seen[key] {
			return
		}
		seen[key] = true
		station, measured := stations[key]
		row := TeamListRow{
			ID:      "team-list-" + strings.TrimPrefix(stationPlateID(node.Session, node.Handle), "station-"),
			Session: node.Session, Handle: node.Handle, Team: teamName,
			Model: node.Label(), State: node.State, StateWord: node.PageWord(),
			WaitingCount: len(node.questions), Coordinator: coordinator, Lead: lead,
			PanelID: teamSessionID(node.Session), Node: node, SessionName: sessionLabel(node.Session),
		}
		if coordinator {
			row.PanelID = "team-coordinator"
		}
		// A fact that the board did not record or count is a word. An empty
		// cell means only that there is nothing.
		row.Doing, row.LastActivity = "not recorded", "not recorded"
		state := StationState(node.State)
		if measured {
			state = station.State
			row.Harness = pageHarnessLabel(station.Harness)
			row.Why = station.StateWhy
			row.Doing = "No task"
			if station.sessionlessWork {
				row.Doing = "assigned to " + station.Handle + ", session not known"
			}
			if len(station.Now) > 0 {
				row.Doing = doingWords(station.Now, cards)
			}
			if len(station.NotCounted) > 0 {
				row.Doing += " · Not counted: " + clean(strings.Join(station.NotCounted, ", "))
			}
			if !station.LastActivity.IsZero() {
				row.LastActivity = age(m.GeneratedAt.Sub(station.LastActivity)) + " ago"
				row.LastAt = station.LastActivity.UTC().Format(time.RFC3339)
			}
		}
		markOld(&row, station)
		if row.Model == "" {
			row.Model = "model not recorded"
		}
		// The filters count the chip the row shows, as the summary does, so
		// a count in the summary is the count on its filter. One overlap
		// stays: an agent the board measured as stalled, at a limit or on a
		// model error is under Needs a look also while it waits for the owner.
		var groups []string
		if teamOrgChip(string(state)) == "look" {
			groups = append(groups, "look")
		}
		switch node.Chip() {
		case "waits":
			groups = append(groups, "you")
		case "running":
			groups = append(groups, "working")
		case "idle":
			groups = append(groups, "idle")
		}
		row.Groups = strings.Join(groups, " ")
		rows = append(rows, row)
	}
	if org.Root != nil {
		add(*org.Root, "All teams", true, false)
	}
	teamSessions := map[string]bool{}
	for _, team := range org.Teams {
		teamSessions[team.Session] = true
		for _, node := range team.Leads {
			add(node, team.Name, false, true)
		}
		for _, group := range [][]TeamOrgNode{team.Consultants, team.Coders, team.Others} {
			for _, node := range group {
				add(node, team.Name, false, false)
			}
		}
	}
	// A team that has no chart is a team in the menu and on its own page,
	// so its agents name it here too.
	noChart := map[string]string{}
	for _, session := range noChartTeams(m.TeamPage.Sessions) {
		noChart[session.Session] = session.Name
	}
	// A base-root compatibility mailbox is not a seat, and a coordinator is
	// the chart's root, so neither is listed from the stations. A
	// coordinator the chart has no root for still gets a row while it waits
	// for the owner: on a prompt in its terminal, or with a question or a
	// review, also from a team's session. The owner never gets a row.
	compatibility := baseCompatibilityMailboxes(m)
	coordinators := map[teamOrgSeatKey]bool{}
	for _, group := range m.Roster {
		for _, seat := range append(append([]RosterAgent{}, group.Agents...), group.Quiet...) {
			coordinators[teamOrgSeatKey{session: seat.Session, handle: seat.Handle}] = seat.Role == "coordinator"
		}
	}
	inboxLinks := teamOrgInboxLinks(m)
	noTeam := func(session, handle string, state StationState) {
		key := teamOrgSeatKey{session: session, handle: handle}
		seat, known := seats[key]
		if seen[key] || seat.Human || teamSessions[session] && seat.Role != "coordinator" {
			return
		}
		node := TeamOrgNode{Session: session, Handle: handle, Model: seat.Model, State: string(state), StateWord: teamStationWord(state)}
		node.setAsks(seatAsks(m.TeamPage.ownerWaiting, session, handle), seatAsks(m.TeamPage.ownerReviews, session, handle), inboxLinks)
		team, onTeam := noChart[session]
		if onTeam = onTeam && seat.Role != "coordinator"; !onTeam {
			team = "Not on a team"
		}
		add(node, team, false, false)
		row := &rows[len(rows)-1]
		row.NoTeam, row.NoChart = !onTeam, onTeam
		row.PanelID = row.ID + "-panel"
		row.UnreadMail = "not counted"
		if known {
			row.UnreadMail = teamOrgSeatMail(seat)
			row.HasUnread = seat.Counted && seat.CountError == "" && seat.UnreadCount > 0
		}
		markOld(row, stations[key])
	}
	for _, station := range m.Stations {
		key := teamOrgSeatKey{session: station.Session, handle: station.Handle}
		if coordinators[key] && waitsOnPrompt(station.State) || !coordinators[key] && !compatibility[key] {
			noTeam(station.Session, station.Handle, station.State)
		}
	}
	// A seat that asked the owner something keeps its row while the ask
	// waits, also when it is no station: the floor drops a quiet seat after
	// the liveness window, and the Inbox still counts its ask.
	for _, ask := range append(slices.Clip(m.TeamPage.ownerWaiting), m.TeamPage.ownerReviews...) {
		noTeam(ask.FromSession, ask.By, StationNotMeasured)
	}
	handles := map[string]int{}
	for _, row := range rows {
		handles[row.Handle]++
	}
	counts := map[string]int{"all": len(rows)}
	for i, row := range rows {
		rows[i].Repeated = handles[row.Handle] > 1
		for _, group := range strings.Fields(row.Groups) {
			counts[group]++
		}
	}
	filters := []TeamListFilter{}
	for _, filter := range []struct{ kind, label string }{{"all", "All"}, {"look", "Needs a look"}, {"you", "Waiting on you"}, {"working", "Working"}, {"idle", "Idle"}} {
		filters = append(filters, TeamListFilter{Kind: filter.kind, Label: filter.label, Count: counts[filter.kind]})
	}
	return rows, filters
}

// baseCompatibilityMailboxes are the base-root mailboxes AMQ keeps for
// older clients: a base-root handle that also exists in a named session
// (amq who calls it "mailbox only"). Such a mailbox has no launch role, no
// identity record, no presence and no hook activity. A base-root seat with
// any of those, or whose handle is in no named session, such as a
// coordinator or a lead with its own mail, is a real seat and stays on Teams.
// So does a mailbox that holds counted unread mail: the owner must see it.
func baseCompatibilityMailboxes(m Model) map[teamOrgSeatKey]bool {
	out := map[teamOrgSeatKey]bool{}
	sessionHandles := map[string]bool{}
	evidence := map[string]bool{}
	for _, group := range m.Roster {
		for _, agent := range append(append([]RosterAgent{}, group.Agents...), group.Quiet...) {
			if group.Session != "" {
				sessionHandles[agent.Handle] = true
				continue
			}
			presence := agent.PresenceSource != "" || agent.PresenceStatus != "" && agent.PresenceStatus != "unknown"
			if agent.Role != "" || agent.Model != "" || !agent.StartedAt.IsZero() || presence || agent.HookActivity != nil {
				evidence[agent.Handle] = true
			}
		}
	}
	for _, station := range m.Stations {
		if station.Session != "" {
			sessionHandles[station.Handle] = true
		}
	}
	for _, station := range m.Stations {
		if station.Session != "" || evidence[station.Handle] || !sessionHandles[station.Handle] || station.Counted && station.Unread > 0 {
			continue
		}
		if station.Role == "" && station.StartedAt.IsZero() && !station.Wake.Live && station.HookActivity == nil {
			out[teamOrgSeatKey{handle: station.Handle}] = true
		}
	}
	return out
}

// doingWords names the cards a seat works on by their titles. A card id is
// a bead, GitHub or Linear reference, not AMQ words, so it never shows.
func doingWords(ids []string, cards map[string]Card) string {
	var titles []string
	untitled := 0
	for _, id := range ids {
		if title := strings.TrimSpace(cards[id].Title); title != "" {
			titles = append(titles, cleanTitle(clean(title)))
		} else {
			untitled++
		}
	}
	if untitled > 0 {
		titles = append(titles, pluralize(untitled, "task")+" with no title")
	}
	return strings.Join(titles, "; ")
}
