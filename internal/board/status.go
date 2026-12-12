package board

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/semver"
)

// StatusView answers what Check and the published sources say needs action.
// It does not repeat Floor's state rules. Missing readings are distinct from
// zero problems, zero turns, or no cost.
type StatusView struct {
	Problems            []Problem           `json:"problems"`
	Seats               []StatusSeat        `json:"seats"`
	Teams               []TeamSession       `json:"teams"`
	NotOnTeam           []TeamSeat          `json:"not_on_team"`
	Coverage            []SourceView        `json:"coverage"`
	NeedsYou            []OwnerItem         `json:"needs_you"`
	NeedsYouUnavailable string              `json:"needs_you_unavailable,omitempty"`
	LeadTurns           []SeatTurns         `json:"lead_turns"`
	TeamsWorking        *int                `json:"teams_working,omitempty"`
	TeamsTotal          int                 `json:"teams_total"`
	CodersWorking       *int                `json:"coders_working,omitempty"`
	CodersTotal         int                 `json:"coders_total"`
	OpenRequests        *int                `json:"open_requests,omitempty"`
	OpenRequestsPartial bool                `json:"open_requests_partial,omitempty"`
	TurnCoverage        []string            `json:"turn_coverage"`
	TurnsUnavailable    string              `json:"turns_unavailable,omitempty"`
	TurnsNote           string              `json:"turns_note,omitempty"`
	Missing             []string            `json:"missing"`
	CoverageIncomplete  bool                `json:"coverage_incomplete"`
	Unavailable         string              `json:"unavailable,omitempty"`
	Unreleased          []UnreleasedSummary `json:"unreleased,omitempty"`
	BoardPublisher      string              `json:"board_publisher,omitempty"`
}

// StatusSeat joins only exact problem/requester identities to a Station.
type StatusSeat struct {
	Station      Station       `json:"station"`
	ProblemKinds []ProblemKind `json:"problem_kinds"`
	Asks         []Ask         `json:"asks"`
}

const (
	statusMissingTeamRoles  = "team_roles_unavailable"
	statusMissingLocalFacts = "local_services_unpublished"
	statusMissingAskLink    = "ask_opener_id_unavailable"
	statusMissingApprovals  = "tool_approvals_unavailable"
)

// SHORTCUT: remove when claude-gap (public source text for native lists) merges.
func publicStatusSource(src SourceView) SourceView {
	redact := func(detail string) string {
		parts := strings.Split(detail, "; ")
		for i, part := range parts {
			switch {
			case strings.HasPrefix(part, unboundClaudeListPrefix):
				parts[i] = "unbound native task list"
			case strings.HasPrefix(part, BoundClaudeListMissingGap):
				parts[i] = "bound native list missing or unsupported"
			}
		}
		return strings.Join(parts, "; ")
	}
	src.Detail = redact(src.Detail)
	src.Coverage.Detail = redact(src.Coverage.Detail)
	return src
}

// StatusFromModel is the one pure Status projection shared by all faces.
// problems must come from healthProblems for this same Model and time.
func StatusFromModel(m Model, problems []Problem) StatusView {
	openRequests := openRequestCount(m)
	teamView := readTeam(m.Roster, m.Stations, m.Usage)
	needsYouUnavailable := ""
	if m.Inbox.ToolApprovalsUnavailable || m.ToolApprovals != nil && m.ToolApprovals.State == "unavailable" {
		needsYouUnavailable = statusMissingApprovals
	}
	needsYou := append([]OwnerItem{}, m.Inbox.Items...)
	for i := range needsYou {
		// Status links to Inbox for action. Do not duplicate executable
		// commands and their private routing roots in this summary face.
		needsYou[i].Answer, needsYou[i].Read, needsYou[i].Notes = nil, nil, nil
	}
	v := StatusView{
		Problems:            PublicProblems(problems),
		Seats:               []StatusSeat{},
		Coverage:            []SourceView{},
		NeedsYou:            needsYou,
		NeedsYouUnavailable: needsYouUnavailable,
		LeadTurns:           []SeatTurns{},
		TurnCoverage:        []string{},
		Teams:               teamView.Sessions, NotOnTeam: teamView.NotOnTeam,
		TeamsWorking: new(int), CodersWorking: new(int),
		Missing:      []string{},
		OpenRequests: &openRequests, OpenRequestsPartial: !m.Requests.Coverage.Complete,
		Unreleased:     append([]UnreleasedSummary{}, m.Unreleased...),
		BoardPublisher: statusBoardPublisher(m),
	}
	// A coordinator heads the fleet, not a team. A named non-lead is a
	// coder; an empty role stays unknown and never becomes one from a handle.
	hasTeam, hasCoder, teamsUnknown, codersUnknown := false, false, false, false
	for _, group := range v.Teams {
		if len(group.Agents) == 0 {
			continue
		}
		// Count only actual team members here too, not a coordinator-only
		// group filtered out at the shared seat-projection boundary.
		hasTeamMembers := slices.ContainsFunc(group.Agents, func(seat TeamSeat) bool {
			return seat.Role == "lead" || teamCoder(seat.Role)
		})
		if !hasTeamMembers {
			continue
		}
		hasTeam = true
		v.TeamsTotal++
		teamWorking, teamUnknown := false, false
		for _, seat := range group.Agents {
			if seat.Role == "coordinator" {
				continue
			}
			unmeasured := seat.State == StationNotMeasured || seat.State == StationUnknown
			teamUnknown = teamUnknown || unmeasured
			teamWorking = teamWorking || seat.State == StationWorking
			if seat.Role == "lead" || seat.Role == "" {
				continue
			}
			hasCoder = true
			v.CodersTotal++
			codersUnknown = codersUnknown || unmeasured
			if seat.State == StationWorking {
				*v.CodersWorking = *v.CodersWorking + 1
			}
		}
		if teamWorking {
			*v.TeamsWorking = *v.TeamsWorking + 1
		}
		teamsUnknown = teamsUnknown || teamUnknown
	}
	if !hasTeam || teamsUnknown {
		v.TeamsWorking = nil
	}
	if !hasCoder || codersUnknown {
		v.CodersWorking = nil
	}
	if !hasTeam && !hasCoder {
		v.Missing = append(v.Missing, statusMissingTeamRoles)
	}
	v.Missing = append(v.Missing, statusMissingLocalFacts, statusMissingAskLink)
	for _, src := range m.Sources {
		v.Coverage = append(v.Coverage, publicStatusSource(src))
	}
	v.CoverageIncomplete = !hasEnabledSources(m.Sources) || slices.ContainsFunc(m.Sources, func(src SourceView) bool {
		return !statusAbsentTool(src) && sourceReadIncomplete(src, m.Config, m.GeneratedAt)
	})
	for _, st := range m.Stations {
		seat := StatusSeat{Station: st, ProblemKinds: []ProblemKind{}, Asks: []Ask{}}
		seen := map[ProblemKind]bool{}
		for _, p := range problems {
			if p.ambiguousSession || p.Handle != st.Handle || p.Session != st.Session {
				continue
			}
			if !seen[p.Kind] {
				seat.ProblemKinds = append(seat.ProblemKinds, p.Kind)
				seen[p.Kind] = true
			}
		}
		for _, a := range m.Asks {
			if a.Human && participantMatchesSeat(a.From, st) {
				seat.Asks = append(seat.Asks, a)
			}
		}
		v.Seats = append(v.Seats, seat)
	}
	if m.Usage == nil {
		v.TurnsUnavailable = "Usage is not in this board publication."
		return v
	}
	v.LeadTurns = append(v.LeadTurns, m.Usage.SeatTurns...)
	v.TurnCoverage = append(v.TurnCoverage, m.Usage.TurnCoverage...)
	cost := pageCost{Window: longestWindow(m.Usage)}
	buildTurnsTable(&cost, m.Usage)
	v.TurnsNote = cost.TurnsNote
	if !m.Usage.HeldSince.IsZero() {
		v.TurnsNote = strings.TrimSpace("Figures from the last complete read; the newest read was partial. " + v.TurnsNote)
	}
	return v
}

func statusForModel(m Model) StatusView {
	var unavailable string
	v := StatusFromModel(m, floorProblems(m, m.GeneratedAt, &unavailable))
	v.Unavailable = unavailable
	if unavailable != "" {
		v.TeamsWorking, v.CodersWorking, v.OpenRequests = nil, nil, nil
	}
	return v
}

// prepareStatus checks freshness only. The selected face runs Check once.
func prepareStatus(_ context.Context, _ Snapshot, m *Model, _ bool) error {
	return publicationFreshness(*m)
}

func statusProblemSummary(v StatusView) (string, string) {
	if v.Unavailable != "" {
		return "-", "check unavailable"
	}
	if v.CoverageIncomplete {
		return strconv.Itoa(len(v.Problems)), "coverage incomplete"
	}
	if len(v.Problems) == 0 {
		return "0", "no check rule fired"
	}
	return strconv.Itoa(len(v.Problems)), "the lead owns them"
}

func statusMissingDetail(code string) string {
	switch code {
	case statusMissingTeamRoles:
		return "Declared team lead and coder roles are not in this publication."
	case statusMissingLocalFacts:
		return "Local runtime services are not published board records."
	case statusMissingAskLink:
		return "A human ask has no retained opener ID for a per-team link."
	default:
		return code
	}
}

type statusTile struct {
	Label, Value, Note, Link string
	Hot                      bool
}

type statusTeam struct {
	Name    string
	Seats   []statusSeat
	HasAsks bool
}

type statusSeat struct {
	Handle, Role, State, Reason, Activity, Why string
	Problem                                    bool
	Asks                                       []Ask
}

type statusSource struct {
	Name, Detail, State string
	Alert, Partial      bool
	Muted               bool
}

type statusTurn struct {
	Seat, Session, Sentence string
	Share                   int
	Title                   string
	CostShare               string
	SeatTokens              string
}

type statusMissingFact struct{ Code, Detail string }

type statusPage struct {
	Unavailable    string
	Age            string
	Board          statusSource
	Wake           statusSource
	Sources        []statusSource
	Tiles          []statusTile
	Missing        []statusMissingFact
	Needs          []statusOwnerItem
	NeedsEmpty     string
	MoreNeeds      int
	Problems       []pageProblem
	Empty          string
	Teams          []statusTeam
	Turns          []statusTurn
	TurnsEmpty     string
	TurnsNote      string
	Releases       []UnreleasedSummary
	BoardPublisher string
}

type statusOwnerItem struct {
	Title, Kind, From, Link string
}

func hasEnabledSources(sources []SourceView) bool {
	return slices.ContainsFunc(sources, func(src SourceView) bool { return src.Status != StatusDisabled })
}

// A typed not-installed tool home is not a read gap for someone without
// that tool. Legacy snapshots without the fact and failed reads stay alerts.
func statusAbsentTool(src SourceView) bool {
	return src.HomeAbsent && src.Status == StatusUnavailable && !src.ReadFailed
}

func statusViewPage(page *pageData, m Model) any {
	v := statusForModel(m)
	p := statusPage{Unavailable: v.Unavailable, Problems: []pageProblem{}, Turns: statusTurnRows(m.Usage, m.GeneratedAt)}
	for _, code := range v.Missing {
		p.Missing = append(p.Missing, statusMissingFact{Code: code, Detail: statusMissingDetail(code)})
	}
	if v.Unavailable != "" {
		p.Empty = v.Unavailable
	} else if len(v.Problems) > 0 {
		p.Empty = ""
	} else if v.CoverageIncomplete && !hasEnabledSources(v.Coverage) {
		p.Empty = "No sources enabled; coverage is incomplete."
	} else if v.CoverageIncomplete {
		p.Empty = "No check rule fired; coverage is incomplete."
	} else {
		p.Empty = "No check rule fired for this publication."
	}
	for _, problem := range v.Problems {
		p.Problems = append(p.Problems, buildFloorProblem(m, problem, m.GeneratedAt))
	}
	problemCount, problemNote := statusProblemSummary(v)
	teamsWorking, teamsNote := "-", "measurement incomplete"
	if v.TeamsTotal == 0 {
		teamsNote = "no declared team roles"
	}
	if v.TeamsWorking != nil {
		teamsWorking = strconv.Itoa(*v.TeamsWorking)
		teamsNote = fmt.Sprintf("of %d teams", v.TeamsTotal)
	} else if v.Unavailable != "" {
		teamsNote = "check unavailable"
	}
	codersWorking, codersNote := "-", "measurement incomplete"
	if v.CodersTotal == 0 {
		codersNote = "no declared coder roles"
	}
	if v.CodersWorking != nil {
		codersWorking = strconv.Itoa(*v.CodersWorking)
		codersNote = fmt.Sprintf("of %s", pluralize(v.CodersTotal, "coder"))
	} else if v.Unavailable != "" {
		codersNote = "check unavailable"
	}
	needsYou, needsNote := strconv.Itoa(len(v.NeedsYou)), "nothing waits"
	if len(v.NeedsYou) > 0 {
		needsNote = "in the Inbox"
	}
	if v.NeedsYouUnavailable != "" {
		needsYou, needsNote = "-", "tool approvals unknown"
	}
	if v.Unavailable != "" {
		needsYou, needsNote = "-", "check unavailable"
	}
	p.NeedsEmpty = "Nothing waits for you."
	if v.NeedsYouUnavailable != "" {
		p.NeedsEmpty = "Tool approval state is unknown; other requests may be missing."
	}
	openRequests, openNote := "-", "check unavailable"
	if v.OpenRequests != nil {
		openRequests = strconv.Itoa(*v.OpenRequests)
		openNote = "open"
		if v.OpenRequestsPartial {
			openNote = fmt.Sprintf("at least %d open", *v.OpenRequests)
		}
	}
	if !m.PublishedAt.IsZero() {
		age := m.GeneratedAt.Sub(m.PublishedAt)
		if age > 0 {
			p.Age = "board " + windowForPeople(age) + " old"
		}
	}
	p.Tiles = []statusTile{
		{Label: "Needs you", Value: needsYou, Note: needsNote, Link: "#view-inbox", Hot: len(v.NeedsYou) > 0 && v.Unavailable == "" && v.NeedsYouUnavailable == ""},
		{Label: "Teams working", Value: teamsWorking, Note: teamsNote},
		{Label: "Coders working", Value: codersWorking, Note: codersNote},
		{Label: "Problems", Value: problemCount, Note: problemNote, Hot: len(v.Problems) > 0},
		{Label: "Open requests", Value: openRequests, Note: openNote},
	}
	for i, item := range v.NeedsYou {
		if i == 5 {
			p.MoreNeeds = len(v.NeedsYou) - i
			break
		}
		href := ""
		if page != nil && page.HasView("inbox") {
			href = "#" + page.Inbox.link(item.ID)
		}
		p.Needs = append(p.Needs, statusOwnerItem{Title: cleanTitle(item.Title), Kind: clean(item.Kind), From: clean(item.From), Link: href})
	}
	cards := m.FlowCards()
	bySeat := map[string]StatusSeat{}
	for _, seat := range v.Seats {
		bySeat[seat.Station.Session+"\x00"+seat.Station.Handle] = seat
	}
	addSeat := func(team *statusTeam, seat TeamSeat) {
		key := seat.Session + "\x00" + seat.Handle
		if seat.Role == "coordinator" {
			return
		}
		role := clean(seat.Role)
		if role == "" {
			role = "unknown role"
		}
		station := Station{Session: seat.Session, Handle: seat.Handle, Harness: seat.Harness, State: seat.State, StateWhy: seat.StateWhy, HookActivity: seat.Activity}
		var exact StatusSeat
		if found, ok := bySeat[key]; ok {
			exact = found
			station = exact.Station
		}
		sum := summarizeStation(station, cards, m.Config, m.GeneratedAt)
		team.HasAsks = team.HasAsks || len(exact.Asks) > 0
		team.Seats = append(team.Seats, statusSeat{
			Handle: clean(seat.Handle), Role: role, State: statusSeatState(seat.State),
			Reason: clean(seat.StateWhy), Activity: clean(sum.HookLine),
			Why: clean(sum.Older), Problem: len(exact.ProblemKinds) > 0, Asks: exact.Asks,
		})
	}
	for _, group := range v.Teams {
		if len(group.Agents) == 0 {
			continue
		}
		team := statusTeam{Name: clean(sessionLabel(group.Session)), Seats: []statusSeat{}}
		for _, seat := range group.Agents {
			addSeat(&team, seat)
		}
		if len(team.Seats) > 0 {
			p.Teams = append(p.Teams, team)
		}
	}
	others := statusTeam{Name: "Not on a team", Seats: []statusSeat{}}
	for _, seat := range v.NotOnTeam {
		addSeat(&others, seat)
	}
	if len(others.Seats) > 0 {
		p.Teams = append(p.Teams, others)
	}
	boardDetail := "published " + m.PublishedAt.UTC().Format(time.RFC3339)
	if !m.ConfirmedAt.IsZero() {
		boardDetail += "; confirmed " + m.ConfirmedAt.UTC().Format(time.RFC3339)
	}
	p.Board = statusSource{Name: "AMQ board", Detail: boardDetail, State: "fresh"}
	if m.Version != "" {
		p.Board.Name += " " + clean(m.Version)
	}
	if m.Stale || v.Unavailable != "" {
		p.Board.State, p.Board.Alert = "STALE", true
	}
	live := 0
	for _, st := range m.Stations {
		if st.Wake.Live {
			live++
		}
	}
	p.Wake = statusSource{Name: "AMQ wake", Detail: "seats a new message wakes"}
	if len(m.Stations) == 0 {
		p.Wake.State = "no recent seats"
	} else {
		p.Wake.State = fmt.Sprintf("%d of %d live", live, len(m.Stations))
		p.Wake.Partial = live < len(m.Stations)
	}
	for _, src := range v.Coverage {
		state := clean(string(src.Status))
		if src.ReadFailed {
			state = "read failed"
		}
		if src.Partial {
			state += ", partial"
		}
		absentTool := statusAbsentTool(src)
		if absentTool {
			state = "not present"
		}
		p.Sources = append(p.Sources, statusSource{
			Name:   "Source " + sourceDisplayName(src.Name),
			Detail: statusSourceDetail(src, m.Config, m.GeneratedAt),
			State:  state, Alert: !absentTool && (src.Status == StatusDegraded || src.Status == StatusUnavailable || src.ReadFailed), Partial: src.Partial, Muted: src.Status == StatusDisabled || absentTool,
		})
	}
	if v.TurnsUnavailable != "" {
		p.TurnsEmpty = v.TurnsUnavailable
	} else if len(v.LeadTurns) == 0 {
		p.TurnsEmpty = "The board has no turn counts yet."
	}
	p.TurnsNote = v.TurnsNote
	p.Releases = v.Unreleased
	p.BoardPublisher = v.BoardPublisher
	return p
}

func statusBoardPublisher(m Model) string {
	current, ok := semver.Parse(m.Version)
	if !ok || len(current.Prerelease) != 0 {
		return ""
	}
	for _, pr := range radarPRs(m) {
		if pr.repo != "avivsinai/agent-message-queue" || pr.release == "" || pr.releaseAt.IsZero() {
			continue
		}
		latest, ok := semver.Parse(pr.release)
		if !ok || len(latest.Prerelease) != 0 || semver.CompareCore(current, latest) >= 0 {
			continue
		}
		return fmt.Sprintf("board publisher v%s; latest AMQ release %s", strings.TrimPrefix(strings.TrimSpace(m.Version), "v"), pr.release)
	}
	return ""
}

func statusTurnRows(u *UsageView, now time.Time) []statusTurn {
	rows := []statusTurn{}
	if u == nil {
		return rows
	}
	totals := turnSeatTotals(u)
	for _, st := range u.SeatTurns {
		base := buildTurnRow(u, st, totals)
		_, money := turnMoney(u, st)
		if !money {
			base.Cost = "not measured"
		}
		row := statusTurn{Seat: base.Name, Session: base.Meta, CostShare: base.Share}
		internal := false
		if kinds := seatKinds(u, st); len(kinds) == 1 && kinds[0] == usage.KindInternal {
			internal = true
			row.SeatTokens = workerTokens(st, u.Accounts)
		}
		if st.DoorbellTurns > 0 && st.DoorbellCost == nil && !internal {
			base.Cost = "not priced"
		}
		all := st.DoorbellTurns + st.OwnerTurns
		if all > 0 {
			row.Share = int(float64(100*st.DoorbellTurns)/float64(all) + .5)
		}
		row.Title = shareWords(float64(row.Share)) + " of turns woken by AMQ mail"
		row.Sentence = fmt.Sprintf("%s: AMQ mail woke %d of %d turns (%d%%). Mail-turn cost: %s",
			base.Name, st.DoorbellTurns, all, row.Share, base.Cost)
		if base.Share != "" {
			row.Sentence += " (" + base.Share + " of seat cost)"
		}
		row.Sentence += ". Owner turns: " + base.Owner + "."
		if base.Median != "" && base.Median != "—" {
			row.Sentence += " Median mail-turn cost: " + base.Median + "."
		}
		if !st.PromptsSince.IsZero() {
			row.Sentence += " Since " + st.PromptsSince.Local().Format("2006-01-02 15:04 MST") + "."
		}
		if _, money := turnMoney(u, st); money && all > 0 && base.Cost != "not priced" && base.Cost != "not measured" {
			since := "the measured window"
			if !st.PromptsSince.IsZero() {
				at := st.PromptsSince.Local()
				clock := now.In(at.Location())
				since = at.Format("3:04 PM")
				if at.Year() != clock.Year() || at.YearDay() != clock.YearDay() {
					since = at.Format("2006-01-02 15:04 MST")
				}
			}
			share := ""
			if base.Share != "" {
				share = " (" + base.Share + " of seat cost)"
			}
			row.Sentence = fmt.Sprintf("%s: AMQ mail woke %d of %d turns (%d%%) and they cost %s%s, since %s. You started the rest.", base.Name, st.DoorbellTurns, all, row.Share, base.Cost, share, since)
		}
		if row.SeatTokens != "" {
			row.Sentence += " Seat tokens: " + row.SeatTokens + "."
		}
		rows = append(rows, row)
	}
	return rows
}

func statusSourceDetail(src SourceView, cfg Config, now time.Time) string {
	if src.Status == StatusDisabled {
		return "disabled by configuration"
	}
	if statusAbsentTool(src) {
		return "the optional tool's home is not present; no read failure"
	}
	var parts []string
	if !src.ObservedAt.IsZero() {
		parts = append(parts, "checked "+src.ObservedAt.UTC().Format(time.RFC3339))
	}
	if sourceReadIncomplete(src, cfg, now) {
		if detail := clean(sourceGap(src).Gap); detail != "" {
			parts = append(parts, detail)
		}
	}
	if len(parts) == 0 {
		return "read in full"
	}
	return strings.Join(parts, "; ")
}

func statusSeatState(state StationState) string {
	switch state {
	case StationLimit:
		return "at its limit"
	case StationDialog:
		return "waits on a prompt"
	case StationDialogMay:
		return "may wait on a prompt"
	default:
		return strings.ToLower(state.Title())
	}
}

func writeStatus(b *strings.Builder, m Model) {
	v := statusForModel(m)
	for _, row := range v.Unreleased {
		fmt.Fprintf(b, "Unreleased %s: %s\n", clean(row.Repo), row.description(m.GeneratedAt))
	}
	if v.BoardPublisher != "" {
		fmt.Fprintf(b, "%s\n", v.BoardPublisher)
	}
	if v.Unavailable != "" {
		b.WriteString("Needs you: check unavailable\n")
		b.WriteString("Teams working: check unavailable\n")
		b.WriteString("Coders working: check unavailable\n")
		b.WriteString("Open requests: check unavailable\n")
	} else {
		if v.NeedsYouUnavailable != "" {
			b.WriteString("Needs you: unknown (tool approvals unavailable)\n")
		} else {
			fmt.Fprintf(b, "Needs you: %d\n", len(v.NeedsYou))
		}
		if v.TeamsWorking == nil {
			reason := "no declared team roles"
			if v.TeamsTotal > 0 {
				reason = "measurement incomplete"
			}
			fmt.Fprintf(b, "Teams working: not measured (%s)\n", reason)
		} else {
			fmt.Fprintf(b, "Teams working: %d of %d teams\n", *v.TeamsWorking, v.TeamsTotal)
		}
		if v.CodersWorking == nil {
			reason := "no declared coder roles"
			if v.CodersTotal > 0 {
				reason = "measurement incomplete"
			}
			fmt.Fprintf(b, "Coders working: not measured (%s)\n", reason)
		} else {
			fmt.Fprintf(b, "Coders working: %d of %s\n", *v.CodersWorking, pluralize(v.CodersTotal, "coder"))
		}
		if v.OpenRequests == nil {
			fmt.Fprintln(b, "Open requests: not measured (check unavailable)")
		} else if v.OpenRequestsPartial {
			fmt.Fprintf(b, "Open requests: at least %d open\n", *v.OpenRequests)
		} else {
			fmt.Fprintf(b, "Open requests: %d open\n", *v.OpenRequests)
		}
	}
	problemCount, problemNote := statusProblemSummary(v)
	fmt.Fprintf(b, "Problems: %s (%s)\n", problemCount, problemNote)
	if v.Unavailable != "" {
		fmt.Fprintf(b, "  %s\n", clean(v.Unavailable))
	}
	for _, item := range v.NeedsYou {
		fmt.Fprintf(b, "  %s (%s, from %s)\n", cleanTitle(item.Title), clean(item.Kind), clean(item.From))
	}
	for _, p := range v.Problems {
		fmt.Fprintf(b, "  %s: %s\n", p.Kind, clean(p.Text))
	}
	for _, seat := range v.Seats {
		fmt.Fprintf(b, "  %s/%s: %s; problems=%d", clean(sessionLabel(seat.Station.Session)), clean(seat.Station.Handle), statusSeatState(seat.Station.State), len(seat.ProblemKinds))
		if current, older := hookActivitySummary(seat.Station.HookActivity, m.GeneratedAt, FreshnessWindow(m.Config)); current != "" {
			fmt.Fprintf(b, "; activity %s", clean(current))
		} else if older != "" {
			fmt.Fprintf(b, "; %s", clean(older))
		}
		for _, a := range seat.Asks {
			fmt.Fprintf(b, "; asks: %q", cleanTitle(a.Subject))
		}
		b.WriteByte('\n')
	}
	for _, src := range v.Coverage {
		if statusAbsentTool(src) {
			continue
		}
		if sourceReadIncomplete(src, m.Config, m.GeneratedAt) {
			fmt.Fprintf(b, "Coverage %s: %s; %s\n", clean(src.Name), src.Status, clean(sourceGap(src).Gap))
		}
	}
	if len(v.Coverage) == 0 {
		b.WriteString("Coverage: no source facts in this publication.\n")
	} else if !hasEnabledSources(v.Coverage) {
		b.WriteString("Coverage: no sources enabled.\n")
	}
	switch {
	case v.TurnsUnavailable != "":
		fmt.Fprintf(b, "Lead turns: %s\n", clean(v.TurnsUnavailable))
	case len(v.LeadTurns) == 0:
		b.WriteString("Lead turns: no turn counts yet.\n")
	default:
		b.WriteString("Lead turns:\n")
	}
	for _, row := range statusTurnRows(m.Usage, m.GeneratedAt) {
		fmt.Fprintf(b, "  %s\n", clean(row.Sentence))
	}
	if v.TurnsNote != "" {
		fmt.Fprintf(b, "Turn coverage: %s\n", clean(v.TurnsNote))
	}
}
