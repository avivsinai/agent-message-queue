package board

import (
	"bufio"
	"context"
	"html/template"
	"io"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

type navPlacement uint8

const (
	primaryNav navPlacement = iota
	secondaryNav
	cliOnly
)

// ViewSpec binds a board selection to its three faces. Web views use the
// partial named after their ID. The first primary work view is the landing page;
// New team leads navigation without becoming the landing page.
type ViewSpec struct {
	ID, Title       string
	route           string
	nav             navPlacement
	navHook         string
	badge           func(Model) int
	page            func(*pageData, Model) any
	text            func(*strings.Builder, Model)
	fields          func(Model) map[string]any
	includesSources bool
	prepare         func(context.Context, Snapshot, *Model, bool) error
}

type viewRegistry []ViewSpec

var boardViews = viewRegistry{
	{
		ID: "newteam", Title: "New team", route: "new-team", nav: primaryNav,
		page: newTeamViewPage, text: writeNewTeam, fields: newTeamFields,
	},
	{
		ID: "inbox", Title: "Inbox", nav: primaryNav,
		prepare: func(_ context.Context, s Snapshot, m *Model, bounded bool) error {
			return s.FillInbox(&m.Inbox, bounded)
		},
		badge:  func(m Model) int { return len(m.Inbox.Items) },
		page:   func(p *pageData, _ Model) any { return p.Inbox },
		text:   func(b *strings.Builder, m Model) { writeInbox(b, m.Inbox, m.GeneratedAt, true) },
		fields: func(m Model) map[string]any { return map[string]any{"inbox": m.Inbox} },
	},
	{
		ID: "home", Title: "Home", nav: cliOnly,
		page:   homeViewPage,
		text:   writeHome,
		fields: homeViewFields,
	},
	{
		ID: "decisions", Title: "Decisions", nav: cliOnly,
		prepare: func(_ context.Context, s Snapshot, m *Model, _ bool) error { return s.FillDecisions(m) },
		page:    func(_ *pageData, m Model) any { return buildDecisionsPage(m) },
		text:    writeDecisions,
		fields:  decisionFields,
	},
	{
		ID: "flow", Title: "Work", route: "work", nav: primaryNav,
		page:   func(p *pageData, m Model) any { return buildFlowPage(m, m.GeneratedAt, p.live, p.Inbox.link) },
		text:   func(b *strings.Builder, m Model) { writeFlow(b, m, m.GeneratedAt) },
		fields: flowViewFields,
	},
	{
		ID: "coders", Title: "Coders", nav: cliOnly,
		page: func(p *pageData, m Model) any {
			view := codersForFace(m)
			linkCoders(&view, p.HasView)
			return view
		},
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
		ID: "floor", Title: "Floor", nav: cliOnly, page: floorViewPage,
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
		page:    func(p *pageData, m Model) any { return buildTeamHTMLViewPage(p, m) },
		text:    func(b *strings.Builder, m Model) { writeTeam(b, m.TeamPage) },
		fields:  teamViewFields,
	},
	{
		ID: "cost", Title: "Usage", route: "usage", nav: primaryNav, page: costViewPage, text: writeUsage,
		fields: costViewFields,
	},
	{
		ID: "status", Title: "Health", route: "health", nav: primaryNav,
		page: statusViewPage, text: writeStatus, prepare: prepareStatus,
		fields: func(m Model) map[string]any {
			return map[string]any{"status": statusForModel(m)}
		},
	},
	{
		ID: "models", Title: "Models", nav: cliOnly,
		page:   func(_ *pageData, m Model) any { return modelsViewPage(m) },
		text:   writeModelsText,
		fields: modelsViewFields,
	},
	{
		ID: "requests", Title: "Requests", nav: cliOnly,
		page: func(_ *pageData, m Model) any { return buildRequestsPage(m, m.GeneratedAt) },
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
			return rulesViewPage{Orders: m.Orders, Instructions: buildInstructionPage(m)}
		},
		text:    writeOrders,
		fields:  func(m Model) map[string]any { return map[string]any{"orders": m.Orders} },
		prepare: func(_ context.Context, s Snapshot, m *Model, _ bool) error { return s.fillOrders(m) },
	},
	{
		ID: "instructions", Title: "Owner instructions", nav: cliOnly,
		page: func(_ *pageData, m Model) any { return buildInstructionPage(m) },
		text: writeInstructions,
		fields: func(m Model) map[string]any {
			return map[string]any{"instructions": m.Instructions, "instructions_read": m.InstructionsRead,
				"instructions_truncated": m.InstructionsTruncated, "instruction_history_unread": m.InstructionHistoryUnread,
				"unrecorded_owner_messages": ownerUnrecordedSummary(m)}
		},
	},
	{
		ID: "projects", Title: "Projects", nav: cliOnly,
		page: func(_ *pageData, m Model) any { return buildProjectDispatchPage(m) },
		fields: func(m Model) map[string]any {
			return map[string]any{"projects": projectMachineFields(m.Projects)}
		},
		text: writeProjectText,
		prepare: func(ctx context.Context, s Snapshot, m *Model, _ bool) error {
			s.AttachProjects(ctx, m)
			return nil
		},
	},
	{
		ID: "roadmap", Title: "Roadmap", nav: cliOnly,
		page: func(_ *pageData, m Model) any { return buildProjectDispatchPage(m) },
		fields: func(m Model) map[string]any {
			return map[string]any{"projects": projectMachineFields(m.Projects)}
		},
		text: writeRoadmapText,
		prepare: func(ctx context.Context, s Snapshot, m *Model, _ bool) error {
			s.AttachProjects(ctx, m)
			return nil
		},
	},
	{
		ID: "history", Title: "History", nav: cliOnly, page: historyPage, text: writeHistory,
		fields: func(m Model) map[string]any { return map[string]any{"historical": m.Historical} },
	},
	{
		ID: "sources", Title: "Sources", nav: cliOnly,
		page: func(p *pageData, _ Model) any { return p }, text: writeSources, includesSources: true,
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

func viewsForConfig(cfg Config) viewRegistry {
	if len(cfg.Pages) == 0 {
		return boardViews
	}
	views := make(viewRegistry, 0, len(cfg.Pages))
	for _, id := range cfg.Pages {
		v, err := boardViews.lookup(id)
		if err != nil || v.nav == cliOnly {
			continue
		}
		v.nav = primaryNav
		if v.badge == nil {
			v.badge = pageSetBadges[v.ID]
		}
		views = append(views, v)
	}
	return views
}

var pageSetBadges = map[string]func(Model) int{
	"decisions": func(m Model) int { return m.Decisions.Total },
	"requests":  openRequestCount,
	"orders":    func(m Model) int { return len(m.Orders) },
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

func (v ViewSpec) routeID() string {
	if v.route != "" {
		return v.route
	}
	return v.ID
}

func teamNeedsLookCount(m Model) int {
	count := 0
	for _, station := range m.Stations {
		switch station.State {
		case StationDialog, StationModelError, StationLimit, StationStalled:
			count++
		}
	}
	return count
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

func buildTeamHTMLViewPage(p *pageData, m Model) TeamViewPage {
	page := m.TeamPage
	if p != nil {
		page.UsageRoster = append(append([]pageSession{}, p.Roster...), p.QuietRoster...)
	}
	floor := buildFloorPage(m, m.GeneratedAt)
	page.RemovableWorktrees = floor.RemovableWorktrees
	for _, session := range floor.Sessions {
		for _, station := range session.Stations {
			if station.OwnerSend {
				page.OwnerSeats = append(page.OwnerSeats, station)
			}
		}
	}
	return page
}

type rulesViewPage struct {
	Orders       []StandingOrder
	Instructions instructionViewPage
}

type viewLink struct {
	ID, Title string
	Icon      bool
	PageSet   bool
	Count     int
	Waiting   bool
	Warn      bool
	Dot       bool
}

type viewSection struct {
	*pageData
	ID, Route, Title string
	Data             any
}

// Render each partial at an HTML text boundary. html/template owns escaping
// from the original model through to the writer, including live write tokens.
func writePage(w io.Writer, m Model, p pageData, views viewRegistry, t *template.Template) error {
	p.PageSet = len(m.Config.Pages) > 0
	p.Navigation = "sidebar"
	p.views = map[string]bool{}
	for _, v := range views {
		if v.nav == cliOnly {
			continue
		}
		p.views[v.ID] = true
		p.views[v.routeID()] = true
		switch v.navHook {
		case "new-team":
			p.NewTeamHook = true
		case "teams":
			p.TeamsHook = true
		}
		if v.nav == primaryNav && v.ID != "newteam" && p.DefaultView == "" {
			p.DefaultView = v.routeID()
		}
		if v.navHook != "" {
			continue
		}
		link := viewLink{ID: v.routeID(), Title: v.Title, Waiting: v.ID == "inbox", PageSet: p.PageSet}
		if len(m.Config.Pages) > 0 {
			link.Icon = true
		} else {
			switch v.ID {
			case "inbox", "flow", "floor", "cost", "team":
				link.Icon = true
			}
		}
		if v.badge != nil {
			link.Count = v.badge(m)
		}
		if v.routeID() == "teams" {
			link.Count = teamNeedsLookCount(m)
			link.Warn = link.Count > 0
		}
		if v.routeID() == "health" {
			link.Dot = p.Health != "" && p.Health != "Fleet: no problems"
		}
		if v.nav == primaryNav {
			p.PrimaryNav = append(p.PrimaryNav, link)
		} else {
			p.SecondaryNav = append(p.SecondaryNav, link)
		}
	}
	if landing, err := views.lookup(m.Config.LandingView); err == nil && landing.nav != cliOnly {
		p.DefaultView = landing.routeID()
	}
	p.BrandView = p.DefaultView
	if p.views["inbox"] {
		p.BrandView = "inbox"
	}
	sections := make([]viewSection, 0, len(views))
	for i := range p.Inbox.Items {
		p.Inbox.Items[i].WriteToken = p.WriteToken
	}
	if p.Inbox.Older != nil {
		for i := range p.Inbox.Older.Owner {
			p.Inbox.Older.Owner[i].WriteToken = p.WriteToken
		}
	}
	for _, v := range views {
		if v.nav == cliOnly {
			continue
		}
		section := viewSection{pageData: &p, ID: v.ID, Route: v.routeID(), Title: v.Title, Data: v.page(&p, m)}
		sections = append(sections, section)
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

func floorViewPage(p *pageData, m Model) any {
	floor := buildFloorPage(m, m.GeneratedAt)
	floor.Roster, floor.QuietRoster = p.Roster, p.QuietRoster
	floor.QuietTitle, floor.RosterNote = p.QuietTitle, p.RosterNote
	return floor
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
