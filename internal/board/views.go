package board

import (
	"bufio"
	"context"
	"html/template"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

type navPlacement uint8

const (
	primaryNav navPlacement = iota
	cliOnly
)

// ViewSpec binds a board selection to its three faces. Web views use the
// partial named after their ID.
type ViewSpec struct {
	ID, Title       string
	route           string
	nav             navPlacement
	badge           func(Model) int
	page            func(*pageData, Model) any
	text            func(*strings.Builder, Model)
	fields          func(Model) map[string]any
	includesSources bool
	prepare         func(context.Context, Snapshot, *Model, bool) error
	// selectionOnly marks a prepare that only refuses a CLI selection of this
	// view. The complete publication serves the same model marked stale.
	selectionOnly bool
}

type viewRegistry []ViewSpec

var boardViews = viewRegistry{
	{
		ID: "newteam", Title: "New team", nav: cliOnly,
		text: writeNewTeam, fields: newTeamFields,
	},
	{
		ID: "inbox", Title: "Inbox", nav: primaryNav,
		prepare: func(_ context.Context, s Snapshot, m *Model, bounded bool) error {
			return s.FillInbox(&m.Inbox, bounded)
		},
		badge:  func(m Model) int { return len(m.Inbox.Items) },
		page:   func(p *pageData, m Model) any { return buildInboxHTMLPage(m, p.WriteToken, p.views) },
		text:   func(b *strings.Builder, m Model) { writeInbox(b, m.Inbox, m.GeneratedAt, true) },
		fields: func(m Model) map[string]any { return map[string]any{"inbox": m.Inbox} },
	},
	{
		ID: "home", Title: "Home", nav: cliOnly,
		text:   writeHome,
		fields: homeViewFields,
	},
	{
		ID: "decisions", Title: "Decisions", nav: cliOnly,
		prepare: func(_ context.Context, s Snapshot, m *Model, _ bool) error { return s.FillDecisions(m) },
		text:    writeDecisions,
		fields:  decisionFields,
	},
	{
		ID: "flow", Title: "Work", route: "work", nav: primaryNav,
		page:   func(p *pageData, m Model) any { return buildWorkViewPage(m, p != nil && p.HasView("inbox")) },
		text:   func(b *strings.Builder, m Model) { writeFlow(b, m, m.GeneratedAt) },
		fields: flowViewFields,
	},
	{
		ID: "coders", Title: "Coders", nav: cliOnly,
		text: func(b *strings.Builder, m Model) { writeCoders(b, codersForFace(m)) },
		fields: func(m Model) map[string]any {
			view := codersForFace(m)
			out := coderFields(view.Rows, view.Models)
			if len(view.ReadNotes) > 0 {
				out["read_notes"] = view.ReadNotes
			}
			return out
		},
		prepare: func(_ context.Context, s Snapshot, m *Model, _ bool) error { s.prepareCoders(m); return nil },
	},
	{
		ID: "floor", Title: "Floor", nav: cliOnly,
		prepare: func(ctx context.Context, s Snapshot, m *Model, _ bool) error {
			s.AttachRemovableWorktrees(ctx, m)
			return nil
		},
		text: func(b *strings.Builder, m Model) { writeFloor(b, m, m.GeneratedAt, false) },
		fields: func(m Model) map[string]any {
			out := map[string]any{"stations": m.Stations, "dormant_mailboxes": m.Dormant}
			if len(m.RemovableWorktrees) > 0 {
				out["removable_worktrees"] = m.RemovableWorktrees
			}
			return out
		},
	},
	{
		ID: "team", Title: "Teams", route: "teams", nav: primaryNav,
		prepare: func(_ context.Context, s Snapshot, m *Model, _ bool) error { s.fillTeam(m); return nil },
		page:    func(p *pageData, m Model) any { return buildTeamHTMLViewPage(m) },
		text:    func(b *strings.Builder, m Model) { writeTeam(b, m.TeamPage) },
		fields:  teamViewFields,
	},
	{
		ID: "cost", Title: "Usage", route: "usage", nav: primaryNav, page: costViewPage, text: writeUsage,
		fields: costViewFields,
	},
	{
		ID: "status", Title: "Health", route: "health", nav: primaryNav,
		page: statusViewPage, text: writeStatus, prepare: prepareStatus, selectionOnly: true,
		fields: func(m Model) map[string]any {
			return map[string]any{"status": statusForModel(m)}
		},
	},
	{
		ID: "models", Title: "Models", nav: cliOnly,
		text:   writeModelsText,
		fields: modelsViewFields,
	},
	{
		ID: "requests", Title: "Requests", nav: cliOnly,
		text: func(b *strings.Builder, m Model) { writeRequests(b, m, m.GeneratedAt) },
		fields: func(m Model) map[string]any {
			out := map[string]any{"requests": requestSummary(m.Requests)}
			if m.ToolApprovals != nil {
				out["tool_approvals"] = m.ToolApprovals
			}
			return out
		},
	},
	{
		ID: "orders", Title: "Rules", route: "rules", nav: primaryNav,
		page: func(_ *pageData, m Model) any {
			return rulesViewPage{Orders: rulesPageOrders(m.Orders), Instructions: buildInstructionPage(m), Permissions: m.ToolPermissions}
		},
		text:    writeOrders,
		fields:  func(m Model) map[string]any { return map[string]any{"orders": m.Orders} },
		prepare: func(_ context.Context, s Snapshot, m *Model, _ bool) error { return s.fillOrders(m) },
	},
	{
		ID: "instructions", Title: "Owner instructions", nav: cliOnly,
		text: writeInstructions,
		fields: func(m Model) map[string]any {
			return map[string]any{"instructions": m.Instructions, "instructions_read": m.InstructionsRead,
				"instructions_truncated": m.InstructionsTruncated, "instruction_history_unread": m.InstructionHistoryUnread,
				"unrecorded_owner_messages": ownerUnrecordedSummary(m)}
		},
	},
	{
		ID: "history", Title: "History", nav: cliOnly, text: writeHistory,
		fields: func(m Model) map[string]any { return map[string]any{"historical": m.Historical} },
	},
	{
		ID: "sources", Title: "Sources", nav: cliOnly,
		text: writeSources, includesSources: true,
		fields: func(m Model) map[string]any { return map[string]any{"sources": m.Sources} },
	},
	{
		ID: "next", Title: "Next", nav: cliOnly, text: writeNext, fields: nextViewFields,
	},
}

// ViewNames returns the selections accepted by the board CLI.
func ViewNames() []string {
	names := make([]string, 0, len(boardViews))
	for _, v := range boardViews {
		names = append(names, v.ID)
	}
	return names
}

// defaultPages is the menu order when the config names no pages. Inbox is
// first, so it is the landing page. The registry keeps the release order,
// which the CLI prints as its view list.
var defaultPages = []string{"inbox", "flow", "team", "orders", "cost", "status"}

func viewsForConfig(cfg Config) viewRegistry {
	pages := cfg.Pages
	if len(pages) == 0 {
		pages = defaultPages
	}
	views := make(viewRegistry, 0, len(pages))
	for _, id := range pages {
		v, err := boardViews.lookup(id)
		if err != nil || v.nav == cliOnly {
			continue
		}
		views = append(views, v)
	}
	return views
}

func openRequestCount(m Model) int {
	n := 0
	for _, requests := range [][]Request{m.Requests.Recent, m.Requests.Older, m.Requests.Undated} {
		for _, r := range requests {
			if r.Open {
				n++
			}
		}
	}
	return n
}

// healthLookCount counts what Health shows that needs a look: each prompt
// that waits for the owner, each problem for the coordinator, and each source
// the project uses that the page does not show as read in full. The lead
// fact of Health names the three parts.
func healthLookCount(m Model, status StatusView) int {
	_, full, total := statusSourceRows(m)
	return status.ownerPrompts() + status.coordinatorProblems() + total - full
}

// needLookWords is the menu's note beside Health. Nothing to look at is no note.
func needLookWords(n int) string {
	switch n {
	case 0:
		return ""
	case 1:
		return "1 needs a look"
	}
	return strconv.Itoa(n) + " need a look"
}

// inboxNowLine is the now-line of the Inbox: what needs a look in Health and
// what is left in the first plan of Usage. Each figure is read from the page
// it links to, as this render built it, so the two can never disagree: the
// Health figure is the note of the menu, and the Usage figure is the first
// reading of that page. A page that this render does not hold, or a figure
// that is not known, has no link.
func inboxNowLine(nav []viewLink, sections []viewSection) []pageNowLink {
	var now []pageNowLink
	for _, link := range nav {
		if link.ID == "health" && link.Note != "" {
			now = append(now, pageNowLink{Route: link.ID, Text: link.Note})
		}
	}
	for _, section := range sections {
		if cost, ok := section.Data.(pageCost); ok {
			if left := cost.planLeft(); left != "" {
				now = append(now, pageNowLink{Route: section.Route, Text: left})
			}
		}
	}
	return now
}

func (v ViewSpec) routeID() string {
	if v.route != "" {
		return v.route
	}
	return v.ID
}

func stationNeedsLook(state StationState) bool {
	switch state {
	case StationDialog, StationModelError, StationLimit, StationStalled:
		return true
	default:
		return false
	}
}

func (views viewRegistry) lookup(id string) (ViewSpec, error) {
	for _, v := range views {
		if v.ID == id {
			return v, nil
		}
	}
	return ViewSpec{}, exitcode.UsageError("unknown board view %q", id)
}

// HasView reports whether this build registered the named view.
func (views viewRegistry) HasView(id string) bool {
	v, err := views.lookup(id)
	return err == nil && v.nav != cliOnly
}

// SelectView resolves a CLI selection and loads any evidence that view needs.
// Project reads use the snapshot's validated canonical root.
func SelectView(ctx context.Context, id string, s Snapshot, m *Model, bounded bool) (ViewSpec, error) {
	v, err := boardViews.lookup(id)
	if err == nil && v.prepare != nil {
		err = v.prepare(ctx, s, m, bounded)
	}
	if err == nil {
		// View preparation can rebuild message-bearing projections. Reapply
		// the idempotent public projection after those exact private joins.
		publicMessageReferences(m)
	}
	if m.Coders != nil {
		linkCoders(m.Coders, viewsForConfig(m.Config).HasView)
	}
	return v, err
}

// JSONFields selects the view's fields before publication metadata is added.
func (v ViewSpec) JSONFields(m Model) map[string]any {
	out := v.fields(publicPathModel(m))
	out["view"] = v.ID
	return out
}

func buildTeamHTMLViewPage(m Model) TeamViewPage {
	page := m.TeamPage
	// A team seat with no declared role gets the asks it made, as its chart
	// card does in pageTeamOrg. The copies keep the model's sessions as the
	// JSON and text read them.
	page.Sessions = slices.Clone(page.Sessions)
	for i := range page.Sessions {
		session := &page.Sessions[i]
		session.Agents = slices.Clone(session.Agents)
		for j := range session.Agents {
			if agent := &session.Agents[j]; agent.Role == "" {
				agent.Waiting = seatAsks(m.TeamPage.ownerWaiting, session.Session, agent.Handle)
				agent.reviews = seatAsks(m.TeamPage.ownerReviews, session.Session, agent.Handle)
			}
		}
	}
	page.NoChart = noChartTeams(page.Sessions)
	// A base-root compatibility mailbox is not a seat. Teams does not show it.
	compatibility := baseCompatibilityMailboxes(m)
	cards := m.FlowCards()
	floor := buildFloorPage(m, m.GeneratedAt, cards)
	stations := map[teamOrgSeatKey]*pageStation{}
	var owners []*pageStation
	for _, session := range floor.Sessions {
		for j := range session.Stations {
			station := &session.Stations[j]
			key := teamOrgSeatKey{session: station.OwnerSendSession, handle: station.Handle}
			stations[key] = station
			if station.OwnerSend && !compatibility[key] {
				owners = append(owners, station)
			}
		}
	}
	page.Org = pageTeamOrg(m)
	page.ListRows, page.ListFilters = buildTeamListRows(m, page.Org, cards)
	listed := map[teamOrgSeatKey]bool{}
	var noChart, noTeam []TeamOrgNode
	for i := range page.ListRows {
		row := &page.ListRows[i]
		key := teamOrgSeatKey{session: row.Session, handle: row.Handle}
		if station := stations[key]; row.OffChart() && station != nil {
			listed[key] = true
			row.WakeCheck, row.Message, row.OwnerSend = station.InspectAction, station.Action, station.OwnerSend
		}
		if row.NoChart {
			noChart = append(noChart, row.Node)
		} else if row.NoTeam {
			noTeam = append(noTeam, row.Node)
		}
	}
	// The chart's summary and pill count the seats and the teams that are
	// not in the chart.
	if page.Org != nil {
		page.Org.noChart, page.Org.noTeam, page.Org.noChartTeams = noChart, noTeam, len(page.NoChart)
	}
	// A seat on no team has one place: its List panel, with the message form
	// or the command. A base-root seat the List does not show as on no team,
	// such as the coordinator, keeps its card.
	for _, station := range owners {
		if !listed[teamOrgSeatKey{session: station.OwnerSendSession, handle: station.Handle}] {
			page.OwnerSeats = append(page.OwnerSeats, *station)
		}
	}
	return page
}

type rulesViewPage struct {
	Orders       []StandingOrder
	Instructions instructionViewPage
	Permissions  *ToolPermissions
}

// clockText is a record's RFC 3339 time in words, or empty when the record
// holds no readable time. A page never shows the stamp itself.
func clockText(value string) string {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return ""
	}
	return clockWords(at)
}

// rulesPageOrders gives the page its own word for a rule that names nobody:
// the record says seats, the page says agents.
func rulesPageOrders(orders []StandingOrder) []StandingOrder {
	orders = slices.Clone(orders)
	for i := range orders {
		if orders[i].Audience == "All seats in this project" {
			orders[i].Audience = "All agents in this project"
		}
	}
	return orders
}

// Empty reports a Rules page with no rule of any kind and nothing unread:
// the page then shows one block in place of three empty groups.
func (p rulesViewPage) Empty() bool {
	in := p.Instructions
	return p.AllCount() == 0 && in.Read && in.ReadError == "" && in.Untracked == "" && in.Truncated == 0 &&
		(p.Permissions == nil || len(p.Permissions.Errors) == 0)
}

// AllCount counts every card on Rules. ActiveCount leaves out the settled
// one-time instructions, which only the All chip shows.
func (p rulesViewPage) AllCount() int {
	n := len(p.Orders) + len(p.Instructions.Rows)
	if p.Permissions != nil {
		n += len(p.Permissions.Items)
	}
	return n
}

func (p rulesViewPage) ActiveCount() int {
	n := p.AllCount()
	for _, row := range p.Instructions.Rows {
		if row.Closed {
			n--
		}
	}
	return n
}

func (p rulesViewPage) PermissionCount(answer ToolPermissionAnswer) int {
	if p.Permissions == nil {
		return 0
	}
	return p.Permissions.Counts[answer]
}

// viewLink is one menu entry. Count is the Inbox count, the only number in
// the menu; Note is words, which Health shows only when it has a problem.
type viewLink struct {
	ID, Title string
	Count     int
	Note      string
}

type viewSection struct {
	*pageData
	ID, Route, Title string
	Data             any
}

// Render each partial at an HTML text boundary. html/template owns escaping
// from the original model through to the writer, including live write tokens.
func writePage(w io.Writer, m Model, p pageData, views viewRegistry, t *template.Template) error {
	p.views = map[string]bool{}
	for _, v := range views {
		if v.nav == cliOnly {
			continue
		}
		p.views[v.ID] = true
		p.views[v.routeID()] = true
		if v.nav == primaryNav && p.DefaultView == "" {
			p.DefaultView = v.routeID()
		}
		link := viewLink{ID: v.routeID(), Title: v.Title}
		if v.badge != nil {
			link.Count = v.badge(m)
		}
		if v.routeID() == "health" {
			status := statusForModel(m)
			p.healthStatus = &status
			link.Note = needLookWords(healthLookCount(m, status))
		}
		p.PrimaryNav = append(p.PrimaryNav, link)
	}
	if landing, err := views.lookup(m.Config.LandingView); err == nil && landing.nav != cliOnly {
		p.DefaultView = landing.routeID()
	}
	p.Teams = openTeamSessions(m.TeamPage.Sessions)
	sections := make([]viewSection, 0, len(views))
	for _, v := range views {
		if v.nav == cliOnly {
			continue
		}
		section := viewSection{pageData: &p, ID: v.ID, Route: v.routeID(), Title: v.Title, Data: v.page(&p, m)}
		sections = append(sections, section)
	}
	for i := range sections {
		if inbox, ok := sections[i].Data.(pageInbox); ok {
			inbox.Now = inboxNowLine(p.PrimaryNav, sections)
			sections[i].Data = inbox
		}
	}
	// Templates emit many small fragments per card. Buffer them once so a
	// large page does not turn every fragment into a separate file write.
	out := bufio.NewWriterSize(w, 64*1024)
	if err := t.ExecuteTemplate(out, "page-start", p); err != nil {
		return err
	}
	for _, section := range sections {
		if err := t.ExecuteTemplate(out, section.ID+".html", section); err != nil {
			return err
		}
	}
	if err := t.ExecuteTemplate(out, "page-end", p); err != nil {
		return err
	}
	return out.Flush()
}

func writeHistory(b *strings.Builder, m Model) {
	b.WriteString("\n== History ==\n")
	if len(m.Historical) == 0 {
		b.WriteString("No historical tasks recorded.\n")
		return
	}
	live := rosterLiveness(m)
	shown := newestCards(m.Historical)
	for _, card := range shown {
		writeCard(b, card, m.GeneratedAt, live)
	}
	writeOmitted(b, len(m.Historical)-len(shown), "historical task")
}

func flowViewFields(m Model) map[string]any {
	var ids []string
	for _, stage := range m.Flow {
		ids = append(ids, stage.CardIDs...)
	}
	fields := map[string]any{"flow": m.Flow, "cards": namedCards(m, ids)}
	if len(m.Unreleased) > 0 {
		fields["unreleased"] = m.Unreleased
	}
	return fields
}

func nextViewFields(m Model) map[string]any {
	var ids []string
	for _, next := range m.Next {
		ids = append(ids, next.CardID)
	}
	fields := map[string]any{"next": m.Next, "cards": namedCards(m, ids)}
	if len(m.Unreleased) > 0 {
		fields["unreleased"] = m.Unreleased
	}
	return fields
}
