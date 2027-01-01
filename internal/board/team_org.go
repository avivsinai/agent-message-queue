package board

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// TeamOrgPage is the read-only chart projection of the already joined Team
// page. It is nil when no open team sessions remain.
type TeamOrgPage struct {
	Root            *TeamOrgNode  `json:"root,omitempty"`
	CoordinatorNote string        `json:"coordinator_note,omitempty"`
	QuestionNote    string        `json:"question_note,omitempty"`
	Teams           []TeamOrgTeam `json:"teams"`
	// noChart are the seats of the noChartTeams teams that have no chart,
	// and noTeam the seats on no team: the List's rows that the chart has no
	// card for. Only the page sets them, so its summary and pill count
	// every row and every team of the List.
	noChart, noTeam []TeamOrgNode
	noChartTeams    int
	old             map[teamOrgSeatKey]bool
}

type TeamOrgTeam struct {
	Session         string        `json:"session"`
	Name            string        `json:"name"`
	RecordReadError bool          `json:"record_read_error,omitempty"`
	LeadNote        string        `json:"lead_note,omitempty"`
	SeatNote        string        `json:"seat_note,omitempty"`
	Leads           []TeamOrgNode `json:"leads,omitempty"`
	Consultants     []TeamOrgNode `json:"consultants,omitempty"`
	Coders          []TeamOrgNode `json:"coders,omitempty"`
	Others          []TeamOrgNode `json:"others,omitempty"`
	// leadCount is the lead count behind an ambiguous LeadNote.
	leadCount int
}

// PageLeadNote is an ambiguous LeadNote in the page's words; the page says
// "no team lead recorded" for every other team without a lead. LeadNote
// keeps the words the terminal and JSON faces have always printed.
func (team TeamOrgTeam) PageLeadNote() string {
	if team.leadCount > 1 {
		return fmt.Sprintf("%d team leads: ambiguous", team.leadCount)
	}
	return ""
}

type TeamOrgNode struct {
	Session      string `json:"session"`
	Handle       string `json:"handle"`
	Model        string `json:"model,omitempty"`
	ModelLabel   string `json:"model_label,omitempty"`
	State        string `json:"state"`
	StateWord    string `json:"state_word"`
	WaitingCount int    `json:"waiting_count"`
	PromptNote   string `json:"prompt_note"`
	Target       string `json:"target,omitempty"`
	HTMLTarget   string `json:"html_target,omitempty"`
	teamName     string
	// questions is what the seat waits on the owner for on the page: the
	// questions WaitingCount counts, then the review requests.
	questions []TeamOwnerQuestion
	// pageTarget is the Inbox link of the first of questions.
	pageTarget string
	// mail, owes, limit and context are the details panel's seat facts in
	// plain words. They are page-only and stay out of the JSON and text faces.
	mail, owes, limit, context string
	// pageModel is the model in the page's plain words.
	pageModel string
}

func (node TeamOrgNode) TeamName() string               { return node.teamName }
func (node TeamOrgNode) Questions() []TeamOwnerQuestion { return node.questions }

type teamOrgSeatKey struct {
	session string
	handle  string
}

type teamOrgIndex struct {
	stations     map[teamOrgSeatKey]Station
	seats        map[teamOrgSeatKey]RosterAgent
	modelLabels  map[teamOrgSeatKey]teamAgentFace
	coordinators map[string][]RosterAgent
	inboxLinks   map[string]string
	now          time.Time
	freshFor     time.Duration
}

func teamOrgViewEnabled(cfg Config, id string) bool {
	return len(cfg.Pages) == 0 || slices.Contains(cfg.Pages, id)
}

func buildTeamOrg(m Model) *TeamOrgPage {
	sessions := openTeamSessions(m.TeamPage.Sessions)
	chart := sessions[:0]
	for _, session := range sessions {
		if !session.rosterOnly {
			chart = append(chart, session)
		}
	}
	sessions = chart
	if len(sessions) == 0 {
		return nil
	}
	index := teamOrgIndex{
		stations:     make(map[teamOrgSeatKey]Station, len(m.Stations)),
		seats:        map[teamOrgSeatKey]RosterAgent{},
		modelLabels:  m.TeamPage.coordinatorLabels,
		coordinators: map[string][]RosterAgent{},
		inboxLinks:   teamOrgInboxLinks(m),
		now:          m.GeneratedAt,
		freshFor:     FreshnessWindow(m.Config),
	}
	for _, station := range m.Stations {
		index.stations[teamOrgSeatKey{session: station.Session, handle: station.Handle}] = station
	}
	for _, group := range m.Roster {
		for _, agents := range [][]RosterAgent{group.Agents, group.Quiet} {
			for _, agent := range agents {
				index.seats[teamOrgSeatKey{session: agent.Session, handle: agent.Handle}] = agent
				if !agent.Human && agent.Role == "coordinator" {
					index.coordinators[agent.Handle] = append(index.coordinators[agent.Handle], agent)
				}
			}
		}
	}
	out := &TeamOrgPage{Teams: make([]TeamOrgTeam, 0, len(sessions))}
	for _, session := range sessions {
		if len(session.QuestionErrors) > 0 {
			out.QuestionNote = "Questions could not be fully read."
			break
		}
	}
	out.Root, out.CoordinatorNote = teamOrgCoordinator(index, sessions)
	for _, session := range sessions {
		team := TeamOrgTeam{
			Session:         session.Session,
			Name:            clean(sessionLabel(session.Session)),
			RecordReadError: session.RecordReadError,
		}
		if session.RecordReadError {
			out.Teams = append(out.Teams, team)
			continue
		}
		for _, agent := range session.Agents {
			node := teamOrgNodeFromFace(index, session.Session, agent)
			switch agent.Role {
			case "consultant":
				team.Consultants = append(team.Consultants, node)
			case "lead":
				team.Leads = append(team.Leads, node)
			default:
				if teamCoder(agent.Role) {
					team.Coders = append(team.Coders, node)
				} else {
					team.Others = append(team.Others, node)
				}
			}
		}
		switch {
		case session.Conversation.LeadStatus == "ambiguous" || session.Conversation.LeadCount > 1 || len(team.Leads) > 1:
			team.leadCount = max(session.Conversation.LeadCount, len(team.Leads))
			team.LeadNote = fmt.Sprintf("%d leads: ambiguous", team.leadCount)
		case len(team.Leads) == 0:
			team.LeadNote = "no lead recorded"
		}
		if len(team.Leads) == 1 && team.LeadNote == "" {
			team.Leads[0].teamName = team.Name
		}
		if len(session.Agents) == 0 {
			team.SeatNote = "no seats"
		}
		out.Teams = append(out.Teams, team)
	}
	return out
}

// pageTeamOrg is a copy of the chart for the page. A team seat with no
// declared role gets the questions and reviews it asked: the team
// conversation, which the JSON and text charts read, counts such a seat only
// in a team with no declared lead, but the page counts every seat that
// waits, as the Inbox does.
func pageTeamOrg(m Model) *TeamOrgPage {
	if m.TeamPage.Org == nil {
		return nil
	}
	org := *m.TeamPage.Org
	org.Teams = slices.Clone(org.Teams)
	links := teamOrgInboxLinks(m)
	for i := range org.Teams {
		others := slices.Clone(org.Teams[i].Others)
		for j, node := range others {
			others[j].setAsks(seatAsks(m.TeamPage.ownerWaiting, node.Session, node.Handle), seatAsks(m.TeamPage.ownerReviews, node.Session, node.Handle), links)
		}
		org.Teams[i].Others = others
	}
	return &org
}

// teamOrgInboxLinks is the Inbox link of each Inbox card: the card when it
// is among the rendered first viewLimit, else the Inbox view. It is nil when
// the page has no Inbox.
func teamOrgInboxLinks(m Model) map[string]string {
	if !teamOrgViewEnabled(m.Config, "inbox") {
		return nil
	}
	shown := make(map[string]bool, viewLimit)
	for _, item := range m.Inbox.Items[:min(len(m.Inbox.Items), viewLimit)] {
		shown[item.ID] = true
	}
	links := make(map[string]string, len(m.Inbox.Items))
	for _, item := range m.Inbox.Items {
		links[item.ID] = "view-inbox"
		if shown[item.ID] {
			links[item.ID] = inboxAnchor(item.ID)
		}
	}
	return links
}

func teamOrgCoordinator(index teamOrgIndex, sessions []TeamSessionPage) (*TeamOrgNode, string) {
	var root *TeamOrgNode
	for _, session := range sessions {
		conversation := session.Conversation
		if session.RecordReadError {
			continue
		}
		if conversation.CoordinatorStatus == "ambiguous" || conversation.CoordinatorCount > 1 {
			if conversation.CoordinatorCount > 0 {
				return nil, fmt.Sprintf("%d coordinators recorded", conversation.CoordinatorCount)
			}
			return nil, "coordinators: ambiguous"
		}
		if conversation.CoordinatorStatus != "recorded" || conversation.Coordinator == "" {
			continue
		}
		candidate := teamOrgRoot(index, conversation)
		if candidate == nil {
			return nil, "coordinator identity is ambiguous"
		}
		if root != nil && (root.Session != candidate.Session || root.Handle != candidate.Handle) {
			return nil, "2 coordinators recorded"
		}
		if root == nil {
			root = candidate
		}
	}
	if root == nil {
		return nil, noCoordinatorNote
	}
	return root, ""
}

// noCoordinatorNote is the released CoordinatorNote of a chart whose teams
// record no coordinator.
const noCoordinatorNote = "no coordinator recorded"

// PageCoordinatorNote says once, in plain words, why the chart shows no
// coordinator. The JSON and the CLI text keep CoordinatorNote.
func (org TeamOrgPage) PageCoordinatorNote() string {
	if org.CoordinatorNote == noCoordinatorNote {
		return "No coordinator yet."
	}
	return "Coordinator: " + org.CoordinatorNote + "."
}

func teamOrgRoot(index teamOrgIndex, conversation TeamConversation) *TeamOrgNode {
	candidates := index.coordinators[conversation.Coordinator]
	if len(candidates) != 1 {
		return nil
	}
	agent := candidates[0]
	key := teamOrgSeatKey{session: agent.Session, handle: agent.Handle}
	station, ok := index.stations[key]
	state := StationUnknown
	why := "no seat evidence recorded"
	if ok {
		state = station.State
		why = station.StateWhy
		if state == "" {
			state = StationUnknown
		}
	}
	seat := TeamSeat{
		Session: agent.Session, Handle: agent.Handle, Role: agent.Role,
		Model: agent.Model, Harness: agent.Harness, State: state, StateWhy: why,
	}
	if ok {
		seat.Activity = station.HookActivity
	}
	faces := teamAgentFaces([]TeamSeat{seat}, index.now, index.freshFor)
	if len(faces) != 1 {
		return nil
	}
	face := faces[0]
	face.modelDisplay, face.pageModel = index.modelLabels[key].modelDisplay, index.modelLabels[key].pageModel
	face.Waiting = conversation.waitingFor(agent.Session, agent.Handle)
	face.reviews = conversation.reviewsFor(agent.Session, agent.Handle)
	node := teamOrgNodeFromFace(index, agent.Session, face)
	return &node
}

func teamOrgNodeFromFace(index teamOrgIndex, session string, face teamAgentFace) TeamOrgNode {
	node := TeamOrgNode{
		Session: session, Handle: clean(face.Handle), Model: clean(face.Model), ModelLabel: clean(face.modelDisplay), pageModel: clean(face.pageModel),
		State: string(face.State), StateWord: teamAgentStateWord(face),
		PromptNote: "prompt state not reported",
	}
	station := index.stations[teamOrgSeatKey{session: session, handle: face.Handle}]
	if station.Dialog != nil {
		switch station.Dialog.State {
		case "open":
			node.PromptNote = "waits on a prompt"
		case "unconfirmed":
			node.PromptNote = "prompt state not confirmed"
		}
	}
	if seat, ok := index.seats[teamOrgSeatKey{session: session, handle: face.Handle}]; ok {
		node.mail, node.owes, node.limit, node.context = teamOrgSeatMail(seat), teamOrgSeatOwes(seat), teamOrgSeatLimit(seat, index.now), teamOrgSeatContext(seat, index.now)
	}
	node.setAsks(face.Waiting, face.reviews, index.inboxLinks)
	return node
}

// setAsks gives the seat what waits for the owner: its questions, then its
// review requests, and the Inbox link of the first one the Inbox shows.
func (node *TeamOrgNode) setAsks(waiting, reviews []TeamOwnerQuestion, inboxLinks map[string]string) {
	node.WaitingCount, node.questions = len(waiting), append(slices.Clip(waiting), reviews...)
	if len(waiting) > 0 {
		node.State = "waits"
	}
	for i, question := range node.questions {
		if target, ok := inboxLinks[cmp.Or(question.key, question.ID)]; ok {
			if i < len(waiting) {
				node.Target = target
			}
			node.pageTarget = inboxHTMLTarget(target)
			break
		}
	}
	node.HTMLTarget = inboxHTMLTarget(node.Target)
}

func writeTeamOrg(b *strings.Builder, org *TeamOrgPage) {
	if org == nil {
		return
	}
	b.WriteString("  Team chart\n")
	if org.Root != nil {
		writeTeamOrgNode(b, "coordinator", *org.Root)
	} else {
		b.WriteString("      coordinator: ")
		b.WriteString(org.CoordinatorNote)
		b.WriteString("\n")
	}
	for _, team := range org.Teams {
		b.WriteString("    ")
		b.WriteString(clean(team.Name))
		if team.Session != "" {
			b.WriteString(" (#team/")
			b.WriteString(team.Session)
			b.WriteString(")")
		}
		b.WriteString("\n")
		if team.RecordReadError {
			b.WriteString("      record could not be read; hierarchy unavailable\n")
			continue
		}
		if team.LeadNote != "" {
			b.WriteString("      ")
			b.WriteString(team.LeadNote)
			b.WriteString("\n")
		}
		if team.SeatNote != "" {
			b.WriteString("      ")
			b.WriteString(team.SeatNote)
			b.WriteString("\n")
		}
		for _, lead := range team.Leads {
			writeTeamOrgNode(b, "lead", lead)
		}
		for _, consultant := range team.Consultants {
			writeTeamOrgNode(b, "consultant", consultant)
		}
		for _, coder := range team.Coders {
			writeTeamOrgNode(b, "coder", coder)
		}
		for _, other := range team.Others {
			writeTeamOrgNode(b, "role not declared", other)
		}
	}
}

func writeTeamOrgNode(b *strings.Builder, role string, node TeamOrgNode) {
	b.WriteString("      ")
	b.WriteString(role)
	b.WriteString(": ")
	b.WriteString(clean(node.Handle))
	b.WriteString(" · ")
	model := node.Model
	if model == "" {
		model = node.ModelLabel
	}
	if model == "" {
		b.WriteString("model not recorded")
	} else {
		b.WriteString(clean(model))
	}
	b.WriteString(" — ")
	b.WriteString(node.StateWord)
	b.WriteString(" — ")
	b.WriteString(pluralize(node.WaitingCount, "question"))
	b.WriteString("\n")
}

// Key names one chart seat for the page script: its session and handle.
func (node TeamOrgNode) Key() string { return node.Session + "/" + node.Handle }

// DOMID is the node's id part in the page. Joining session and handle with
// "-" let a-b/c and a/b-c share an id, so it hashes the Key like the
// station plates do.
func (node TeamOrgNode) DOMID() string {
	return strings.TrimPrefix(stationPlateID(node.Session, node.Handle), "station-")
}

// Label is the model a chart card shows, in plain words. The details panel
// and the List show the same value. It is empty when no model is known.
func (node TeamOrgNode) Label() string { return cmp.Or(node.pageModel, plainModelName(node.Model)) }

// CardLabel is the short model name on the seat's chart card.
func (node TeamOrgNode) CardLabel() string { return pageCardModel(node.Label()) }

// Chip is the seat's state chip on the chart. A review that waits for the
// owner makes it "waits", as a question does.
func (node TeamOrgNode) Chip() string {
	if len(node.questions) > 0 {
		return "waits"
	}
	return teamOrgChip(node.State)
}

// PageWord is the seat's state word on the page.
func (node TeamOrgNode) PageWord() string {
	if len(node.questions) > 0 {
		return "waits for you"
	}
	return pageSeatWord(node.State, node.StateWord)
}

// PageTarget is the Inbox link of the seat's details panel.
func (node TeamOrgNode) PageTarget() string { return node.pageTarget }

// AskHead is the head of the seat's details panel: what waits for the owner.
func (node TeamOrgNode) AskHead() string {
	var parts []string
	if node.WaitingCount > 0 {
		parts = append(parts, pluralize(node.WaitingCount, "question"))
	}
	if reviews := len(node.questions) - node.WaitingCount; reviews > 0 {
		parts = append(parts, pluralize(reviews, "review"))
	}
	if len(node.questions) == 1 {
		return parts[0] + " waits for you"
	}
	return strings.Join(parts, " and ") + " wait for you"
}

// waitsOnPrompt says that the terminal of a seat in this state shows a
// prompt that only a person can answer. Teams counts such a seat as waiting
// for the owner, and Health counts its problem apart from the coordinator's.
func waitsOnPrompt(state StationState) bool {
	return state == StationDialog || state == StationDialogMay
}

// teamOrgChip maps a seat state to a state chip: the reference states, plus
// "look" for the seats AMQ marks as stalled, at a limit or stopped on a
// model error.
func teamOrgChip(state string) string {
	if waitsOnPrompt(StationState(state)) {
		return "waits"
	}
	switch StationState(state) {
	case StationWorking:
		return "running"
	case StationQuiet:
		return "idle"
	case StationOff:
		return "off"
	case "waits":
		return "waits"
	case StationStalled, StationLimit, StationModelError:
		return "look"
	}
	return "unknown"
}

// Every chart column keeps one width so the bar's half columns line up:
// 220 px a team, plus 160 px when any team has consultants.
const (
	teamOrgColumn         = 220
	teamOrgConsultantSlot = 160
)

// teamOrgChart is the HTML layout of the Team chart: the coordinator on
// top, one column a team, and the path from the coordinator to every seat
// that waits for the owner.
type teamOrgChart struct {
	Summary     string
	Waiting     []TeamOrgNode
	RootHot     bool
	Column      int
	Width       int
	Consultants bool
	Unreadable  int
	Columns     []teamOrgChartColumn
	Details     []teamOrgDetail
}

type teamOrgChartColumn struct {
	Team                      TeamOrgTeam
	Head                      *TeamOrgNode
	LeftBar, MidBar, RightBar string
	EdgeHot                   bool
	Rows                      []teamOrgChartRow
}

// teamOrgChartRow is one seat under the team lead. Up and Down are the two
// halves of its wire to the column.
type teamOrgChartRow struct {
	Node     TeamOrgNode
	Label    string
	Up, Down string
}

type teamOrgDetail struct {
	Node   TeamOrgNode
	Kicker string
	TeamID string
	Facts  []teamOrgFact
}

type teamOrgFact struct{ Key, Value string }

func buildTeamOrgChart(org *TeamOrgPage) teamOrgChart {
	chart := teamOrgChart{Column: teamOrgColumn}
	if org == nil {
		chart.Summary = "No teams yet."
		return chart
	}
	seen := map[string]bool{}
	chips := map[string]int{}
	old := 0
	count := func(node TeamOrgNode) {
		if seen[node.Key()] {
			return
		}
		seen[node.Key()] = true
		if org.old[teamOrgSeatKey{session: node.Session, handle: node.Handle}] {
			old++
			return
		}
		chips[node.Chip()]++
		if node.Chip() == "waits" {
			chart.Waiting = append(chart.Waiting, node)
		}
	}
	if org.Root != nil {
		count(*org.Root)
	}
	n := len(org.Teams)
	var waitCols []int
	leads := 0
	for i, team := range org.Teams {
		waits := false
		for _, group := range [][]TeamOrgNode{team.Leads, team.Consultants, team.Coders, team.Others} {
			for _, node := range group {
				count(node)
				waits = waits || node.Chip() == "waits"
			}
		}
		if waits {
			waitCols = append(waitCols, i)
		}
		if len(team.Consultants) > 0 {
			chart.Consultants = true
		}
		if team.RecordReadError {
			chart.Unreadable++
		}
		leads += len(team.Leads)
	}
	if chart.Consultants {
		chart.Column += teamOrgConsultantSlot
	}
	chart.Width = max(n*chart.Column+8, 360)
	chart.RootHot = len(waitCols) > 0
	// A team with no chart, and an agent on no team, have no card in the
	// chart. The summary counts them with the others, so its totals are the
	// List's, and says how many agents are on no team.
	for _, node := range org.noChart {
		count(node)
	}
	inTeams, teams := len(seen), n+org.noChartTeams
	for _, node := range org.noTeam {
		count(node)
	}
	text := "No teams yet. "
	if teams > 0 {
		text = pluralize(inTeams, "agent") + " in " + pluralize(teams, "team") + ". "
		if len(seen) > inTeams {
			text = fmt.Sprintf("%s: %d in %s, %d not on a team. ", pluralize(len(seen), "agent"), inTeams, pluralize(teams, "team"), len(seen)-inTeams)
		}
	}
	// Every chip has its count, in the legend's order, so the counts add up
	// to the agent total. A count of zero is left out.
	var more []string
	for _, part := range []struct{ chip, one, many string }{
		{"waits", "waits for you", "wait for you"},
		{"running", "running", "running"}, {"idle", "idle", "idle"}, {"look", "needs a look", "need a look"},
		{"off", "off", "off"}, {"unknown", "no signal", "no signal"},
	} {
		switch n := chips[part.chip]; n {
		case 0:
		case 1:
			more = append(more, "1 "+part.one)
		default:
			more = append(more, fmt.Sprintf("%d %s", n, part.many))
		}
	}
	chart.Summary = strings.TrimSpace(text + strings.Join(more, ", "))
	if old > 0 {
		if len(more) > 0 {
			chart.Summary += ", and"
		}
		chart.Summary += fmt.Sprintf(" %d old", old)
	}
	if len(more) > 0 || old > 0 {
		chart.Summary += "."
	}
	// The bar is measured in half columns: column i spans [2i, 2i+2], its
	// centre is 2i+1, and the coordinator's stub lands on n, the middle.
	onPath := func(from, to int) bool {
		for _, w := range waitCols {
			c := 2*w + 1
			if min(n, c) <= from && to <= max(n, c) {
				return true
			}
		}
		return false
	}
	if org.Root != nil {
		facts := []teamOrgFact{{"Talks to", "You, and " + pluralize(leads, "team lead")}}
		chart.Details = append(chart.Details, teamOrgDetail{Node: *org.Root, Kicker: "Head of the fleet", Facts: append(facts, teamOrgSeatFacts(*org.Root)...)})
	}
	for i, team := range org.Teams {
		hotCol := slices.Contains(waitCols, i)
		leftHot := i > 0 && onPath(2*i, 2*i+1)
		rightHot := i < n-1 && onPath(2*i+1, 2*i+2)
		col := teamOrgChartColumn{Team: team, LeftBar: "bar-half", MidBar: "bar-mid", RightBar: "bar-half"}
		switch {
		case i == 0:
			col.LeftBar += " none"
		case leftHot:
			col.LeftBar += " hot"
		}
		switch {
		case i == n-1:
			col.RightBar += " none"
		case rightHot:
			col.RightBar += " hot"
		}
		if hotCol || (leftHot && rightHot) || (2*i+1 == n && (leftHot || rightHot)) {
			col.MidBar += " hot-top"
		}
		if hotCol {
			col.MidBar += " hot"
		}
		teamID := teamSessionID(team.Session)
		var rows []teamOrgChartRow
		if len(team.Leads) == 1 && team.LeadNote == "" {
			head := team.Leads[0]
			col.Head = &head
			facts := []teamOrgFact{}
			if org.Root != nil {
				facts = append(facts, teamOrgFact{"Reports to", org.Root.Handle})
			}
			facts = append(facts, teamOrgFact{"Coders", cmp.Or(teamOrgHandles(team.Coders), "none")}, teamOrgFact{"Consultants", teamOrgHandles(team.Consultants)})
			chart.Details = append(chart.Details, teamOrgDetail{Node: head, Kicker: "Team lead of " + team.Name, TeamID: teamID, Facts: append(facts, teamOrgSeatFacts(head)...)})
		} else {
			for _, lead := range team.Leads {
				rows = append(rows, teamOrgChartRow{Node: lead, Label: "team lead"})
				chart.Details = append(chart.Details, teamOrgDetail{Node: lead, Kicker: "Team lead of " + team.Name, TeamID: teamID, Facts: teamOrgSeatFacts(lead)})
			}
		}
		for _, consultant := range team.Consultants {
			col.EdgeHot = col.EdgeHot || consultant.Chip() == "waits"
			facts := []teamOrgFact{}
			if col.Head != nil {
				facts = append(facts, teamOrgFact{"Talks to", col.Head.Handle + " only"})
			}
			chart.Details = append(chart.Details, teamOrgDetail{Node: consultant, Kicker: "Consultant of " + team.Name, TeamID: teamID, Facts: append(facts, teamOrgSeatFacts(consultant)...)})
		}
		for _, coder := range team.Coders {
			label := "coder"
			if coder.CardLabel() != "" {
				label = coder.CardLabel() + " coder"
			}
			rows = append(rows, teamOrgChartRow{Node: coder, Label: label})
			facts := []teamOrgFact{}
			if col.Head != nil {
				facts = append(facts, teamOrgFact{"Reports to", col.Head.Handle})
			}
			chart.Details = append(chart.Details, teamOrgDetail{Node: coder, Kicker: "Coder in " + team.Name, TeamID: teamID, Facts: append(facts, teamOrgSeatFacts(coder)...)})
		}
		for _, other := range team.Others {
			rows = append(rows, teamOrgChartRow{Node: other, Label: "role not declared"})
			chart.Details = append(chart.Details, teamOrgDetail{Node: other, Kicker: "Role not declared in " + team.Name, TeamID: teamID, Facts: teamOrgSeatFacts(other)})
		}
		lastWait := -1
		for j, row := range rows {
			if row.Node.Chip() == "waits" {
				lastWait = j
			}
		}
		for j := range rows {
			rows[j].Up, rows[j].Down = "wire-up", "wire-down"
			if j <= lastWait {
				rows[j].Up += " hot-up"
			}
			if rows[j].Node.Chip() == "waits" {
				rows[j].Up += " hot-tick"
			}
			switch {
			case j == len(rows)-1:
				rows[j].Down += " none"
			case j < lastWait:
				rows[j].Down += " hot"
			}
		}
		col.Rows = rows
		chart.Columns = append(chart.Columns, col)
	}
	return chart
}

func teamOrgSeatFacts(node TeamOrgNode) []teamOrgFact {
	return []teamOrgFact{
		{"Model", cmp.Or(node.Label(), "not recorded")},
		{"AMQ session", sessionLabel(node.Session)},
		{"Prompt", node.PromptNote},
		{"Unread mail", node.mail},
		{"Owes", node.owes},
		{"Usage limit", node.limit},
		{"Context", node.context},
	}
}

// teamOrgSeatMail is the seat's unread mail in plain words. Mail that does
// not wake the seat is counted apart, without an age.
func teamOrgSeatMail(seat RosterAgent) string {
	if seat.CountError != "" || !seat.Counted {
		return "not counted"
	}
	eligible, passive, oldest, _ := seat.splitUnread()
	var parts []string
	if eligible > 0 {
		parts = append(parts, pluralize(eligible, "unread message")+", oldest "+age(seconds(oldest)))
	}
	switch {
	case passive == 1:
		parts = append(parts, "1 message that does not wake it")
	case passive > 1:
		parts = append(parts, pluralize(passive, "message")+" that do not wake it")
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, "; ")
}

// teamOrgSeatOwes counts the open requests the seat must answer or complete.
func teamOrgSeatOwes(seat RosterAgent) string {
	if seat.Obligations == 0 {
		return ""
	}
	return pluralize(seat.Obligations, "open request")
}

// teamOrgSeatLimit names a reached account limit while its reset is ahead.
func teamOrgSeatLimit(seat RosterAgent, now time.Time) string {
	l := seat.LimitReached
	if l == nil || !reachedLimitInForce(*l, now) {
		return ""
	}
	return "reached: " + limitWhy(*l, now)
}

// teamOrgSeatContext is the size of the seat's latest prompt and its age.
func teamOrgSeatContext(seat RosterAgent, now time.Time) string {
	if len(seat.Usage) == 0 || seat.Usage[0].LastAt.IsZero() || seat.Usage[0].LastContextTokens == 0 {
		return ""
	}
	last := seat.Usage[0]
	return si(last.LastContextTokens) + " tokens in the latest prompt, " + age(now.Sub(last.LastAt)) + " ago"
}

func teamOrgHandles(nodes []TeamOrgNode) string {
	handles := make([]string, 0, len(nodes))
	for _, node := range nodes {
		handles = append(handles, node.Handle)
	}
	return strings.Join(handles, ", ")
}
