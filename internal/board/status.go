package board

import (
	"context"
	"fmt"
	"path/filepath"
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
	Machine             StatusMachine       `json:"machine"`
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

// statusFromModel is the one pure Status projection shared by all faces.
// problems must come from healthProblems for this same Model and time.
func statusFromModel(m Model, problems []Problem) StatusView {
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
		Problems:            PublicProblems(problems, m),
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
		Machine:        statusMachine(m.freshness.Machine, m.GeneratedAt),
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
	v.Coverage = append(v.Coverage, m.Sources...)
	v.CoverageIncomplete = !hasEnabledSources(m.Sources) || slices.ContainsFunc(m.Sources, func(src SourceView) bool {
		return sourceReadIncomplete(src, m.Config, m.GeneratedAt)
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
	v.TurnsUnavailable = m.Usage.NotReadWhy
	v.LeadTurns = append(v.LeadTurns, m.Usage.SeatTurns...)
	v.TurnCoverage = append(v.TurnCoverage, m.Usage.TurnCoverage...)
	cost := pageCost{Window: longestWindow(m.Usage)}
	buildTurnsTable(&cost, m.Usage, HarnessLabel)
	v.TurnsNote = strings.TrimSpace(cost.TurnsNote + " " + cost.TurnsPartial)
	if !m.Usage.HeldSince.IsZero() {
		v.TurnsNote = strings.TrimSpace("Figures from the last complete read; no newer complete read. " + v.TurnsNote)
	}
	return v
}

func statusForModel(m Model) StatusView {
	var unavailable string
	v := statusFromModel(m, floorProblems(m, m.GeneratedAt, &unavailable))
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
		return "This snapshot does not say which agents are team leads or coders."
	case statusMissingLocalFacts:
		return "Programs that run on this computer are not part of the board snapshot."
	case statusMissingAskLink:
		return "A question to you does not link to the team page of the agent that asked it."
	default:
		return code
	}
}

type statusSource struct {
	Name, Detail, State string
	Gap, Age            string
	// Note is the source row's plain words. Gap only picks the state words.
	Note string
	// Reason is the public reason a failed or partly read source gives,
	// such as "bd not on PATH" or "1 unreadable messages". The page shows it
	// under Read details.
	Reason         string
	Alert, Partial bool
	Muted          bool
	// Steps are the owner steps the board detects for this source, such as
	// binding a Claude task list. A command step is copied, never shown.
	Steps       []ownerStep
	NothingToDo bool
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
	Health         string
	Age            string
	Board          statusSource
	Wake           statusSource
	Sources        []statusSource
	Missing        []statusMissingFact
	Problems       []pageProblem
	More           []pageProblem
	Empty          string
	Releases       []UnreleasedSummary
	BoardPublisher string
	SourcesFull    int
	SourcesTotal   int
	ProblemCount   int
	// Prompts counts the agents that wait on a prompt only the owner can
	// answer, from the moment Teams says so. CoordinatorProblems counts
	// the other problems. The lead fact names the two apart.
	Prompts, CoordinatorProblems int
	Limits                       []pageCostLimit
	// Mailboxes are the page's mailbox rows: messages AMQ set aside and
	// mailbox names AMQ does not accept. The text and JSON faces keep
	// their own words.
	Mailboxes []statusMailbox
	// RemovableWorktrees are the merged, clean worktrees the owner can remove.
	RemovableWorktrees []pageRemovableWorktree
}

// SourcesNotFull counts the sources the project uses that the page does not
// show as read in full. The menu adds it to the problems.
func (p statusPage) SourcesNotFull() int { return p.SourcesTotal - p.SourcesFull }

// ownerPrompt says that a problem is a prompt of an agent that waits on it
// by the rule of the Teams page, so Health does not give the coordinator a
// prompt that Teams says waits for the owner.
func (v StatusView) ownerPrompt(problem Problem) bool {
	return problem.Kind == ProblemSeatWaitsOnDialog && slices.ContainsFunc(v.Seats, func(seat StatusSeat) bool {
		return seat.Station.Session == problem.Session && seat.Station.Handle == problem.Handle && waitsOnPrompt(seat.Station.State)
	})
}

// ownerPrompts counts the agents that wait on a prompt, as Teams does: from
// the moment the prompt opens. The problem row of a prompt comes later,
// after Config.DialogWait, with the Inbox row and the notice.
func (v StatusView) ownerPrompts() int {
	n := 0
	for _, seat := range v.Seats {
		if waitsOnPrompt(seat.Station.State) {
			n++
		}
	}
	return n
}

// coordinatorProblems counts the problems that the coordinator fixes.
func (v StatusView) coordinatorProblems() int {
	n := 0
	for _, problem := range v.Problems {
		if !v.ownerPrompt(problem) {
			n++
		}
	}
	return n
}

// statusMailbox is one mailbox row on Health. Action is a read-only
// command the board cannot run itself: copied, never shown.
type statusMailbox struct {
	Name, Detail, State string
	Action              *Action
}

// statusMailboxes lists each agent mailbox that holds set-aside messages or
// has a name AMQ does not accept, in roster order.
func statusMailboxes(m Model) []statusMailbox {
	var out []statusMailbox
	for _, group := range m.Roster {
		for _, agent := range append(append([]RosterAgent{}, group.Agents...), group.Quiet...) {
			if agent.Human {
				continue
			}
			handle, session := clean(agent.Handle), clean(sessionLabel(agent.Session))
			if !agent.ValidHandle {
				out = append(out, statusMailbox{
					Name:   "Unusable mailbox: " + handle,
					Detail: "AMQ does not accept this mailbox name in " + session + ", so no message reaches it.",
					State:  "unusable",
				})
				continue
			}
			if agent.DLQCount == 0 {
				continue
			}
			row := statusMailbox{
				Name:   "Messages set aside: " + handle,
				Detail: pluralize(agent.DLQCount, "message") + " to " + handle + " in " + session + " could not be read, so AMQ set them aside.",
				State:  "set aside",
			}
			if action, ok := dlqList(m.BaseRoot, agent.Session, agent.Handle); ok {
				row.Detail += " To see them, run the command in the project folder."
				row.Action = &action
			}
			out = append(out, row)
		}
	}
	return out
}

// dlqList builds the read-only list of one mailbox's set-aside messages.
func dlqList(baseRoot, session, handle string) (Action, bool) {
	if !filepath.IsAbs(baseRoot) || hasControl(baseRoot) || !validHandle(handle) || session != "" && !validHandle(session) {
		return Action{}, false
	}
	return newProjectAction(filepath.Join(baseRoot, session), session, handle, "list set-aside messages", "amq", "dlq", "list", "--me", handle), true
}

func hasEnabledSources(sources []SourceView) bool {
	return slices.ContainsFunc(sources, func(src SourceView) bool { return src.Status != StatusDisabled })
}

// A source that is typed as not set up is not a read gap for someone who
// does not use it. Legacy snapshots without the fact and failed reads stay alerts.
func statusAbsentTool(src SourceView) bool {
	return src.HomeAbsent && src.Status == StatusUnavailable && !src.ReadFailed
}

// statusSourceAlert says that a source the project uses failed or is degraded.
func statusSourceAlert(src SourceView) bool {
	return !statusAbsentTool(src) && (src.Status == StatusDegraded || src.Status == StatusUnavailable || src.ReadFailed)
}

func statusViewPage(page *pageData, m Model) any {
	var v StatusView
	if page != nil && page.healthStatus != nil {
		v = *page.healthStatus
	} else {
		v = statusForModel(m)
	}
	health := ""
	if page != nil {
		health = page.Health
	}
	p := statusPage{Unavailable: v.Unavailable, Health: health, Problems: []pageProblem{}}
	for _, code := range v.Missing {
		p.Missing = append(p.Missing, statusMissingFact{Code: code, Detail: statusMissingDetail(code)})
	}
	if v.Unavailable != "" {
		p.Empty = pageProblemsNote(v.Unavailable)
	} else if len(v.Problems) > 0 {
		p.Empty = ""
	} else if v.CoverageIncomplete && !hasEnabledSources(v.Coverage) {
		p.Empty = "No problems found. No source is turned on, so the board checked nothing."
	} else if v.CoverageIncomplete {
		p.Empty = "No problems found. The board could not read every source, so it can miss a problem."
	} else {
		p.Empty = "No problems found."
	}
	byRow := map[string]pageProblem{}
	for _, problem := range v.Problems {
		byRow[healthProblemName(problem)+"\x00"+string(problem.Kind)+"\x00"+problem.Text] = buildFloorProblem(m, problem, m.GeneratedAt)
	}
	visible, hidden := buildHealthProblems(v)
	p.ProblemCount = len(visible) + len(hidden)
	p.Prompts, p.CoordinatorProblems = v.ownerPrompts(), v.coordinatorProblems()
	for _, rows := range []struct {
		items []HealthProblem
		to    *[]pageProblem
	}{{visible, &p.Problems}, {hidden, &p.More}} {
		for _, item := range rows.items {
			row := byRow[item.Name+"\x00"+item.State+"\x00"+item.Detail]
			row.TeamsLink = row.SeatID != "" && page != nil && page.HasView("teams")
			*rows.to = append(*rows.to, row)
		}
	}
	if !m.PublishedAt.IsZero() {
		age := m.GeneratedAt.Sub(m.PublishedAt)
		if age > 0 {
			p.Age = "board " + windowForPeople(age) + " old"
		}
	}
	// Readable ages only. The version is in Snapshot details, not here.
	boardDetail := ""
	if !m.PublishedAt.IsZero() {
		boardDetail = "Published " + age(m.GeneratedAt.Sub(m.PublishedAt)) + " ago"
		if !m.ConfirmedAt.IsZero() {
			boardDetail += ", last checked " + age(m.GeneratedAt.Sub(m.ConfirmedAt)) + " ago"
		}
	}
	p.Board = statusSource{Name: "AMQ board", Detail: boardDetail, State: "up to date"}
	if m.Stale || v.Unavailable != "" {
		p.Board.State, p.Board.Alert = "out of date", true
	}
	live := 0
	for _, st := range m.Stations {
		if st.Wake.Live {
			live++
		}
	}
	// With no agent the row has no fact, and the page leaves it out.
	p.Wake = statusSource{Name: "Message delivery", Detail: "Agents that get a message when one arrives"}
	if len(m.Stations) > 0 {
		p.Wake.State = fmt.Sprintf("%d of %d live", live, len(m.Stations))
		p.Wake.Partial = live < len(m.Stations)
	}
	p.Sources, p.SourcesFull, p.SourcesTotal = statusSourceRows(m)
	p.Releases = v.Unreleased
	if current, latest := statusBoardRelease(m); latest != "" {
		p.BoardPublisher = fmt.Sprintf("This board runs version %s. AMQ %s is out.", current, strings.TrimPrefix(latest, "v"))
	}
	if m.Usage != nil {
		p.Limits = accountLimitPages(m.Usage, m.GeneratedAt)
	}
	p.Mailboxes = statusMailboxes(m)
	p.RemovableWorktrees = pageRemovableWorktrees(m)
	return p
}

func statusBoardPublisher(m Model) string {
	current, latest := statusBoardRelease(m)
	if latest == "" {
		return ""
	}
	return fmt.Sprintf("board publisher v%s; latest AMQ release %s", current, latest)
}

// statusBoardRelease returns the board's version without a "v" and a newer
// AMQ release, or "" when the board is current or its version is unknown.
func statusBoardRelease(m Model) (current, latest string) {
	version, ok := semver.Parse(m.Version)
	if !ok || len(version.Prerelease) != 0 {
		return "", ""
	}
	for _, pr := range radarPRs(m) {
		if pr.repo != "avivsinai/agent-message-queue" || pr.release == "" || pr.releaseAt.IsZero() {
			continue
		}
		release, ok := semver.Parse(pr.release)
		if !ok || len(release.Prerelease) != 0 || semver.CompareCore(version, release) >= 0 {
			continue
		}
		return strings.TrimPrefix(strings.TrimSpace(m.Version), "v"), pr.release
	}
	return "", ""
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

// statusSourceRows are the Sources rows of Health. total counts the sources
// the project uses, and full those whose State is "Read". The menu and the
// lead fact both count from here, so they name one number for one fact.
func statusSourceRows(m Model) (rows []statusSource, full, total int) {
	for _, src := range m.Sources {
		absentTool := statusAbsentTool(src)
		if src.Status != StatusDisabled && !absentTool {
			total++
		}
		alert := statusSourceAlert(src)
		sourceWords := sourceGap(src)
		gap := ""
		if sourceReadIncomplete(src, m.Config, m.GeneratedAt) {
			gap = sourceWords
		}
		unbound := 0
		for _, part := range strings.Split(src.Coverage.Detail, "; ") {
			if strings.HasPrefix(part, unboundClaudeListPrefix) {
				unbound++
			}
		}
		unboundNote := ""
		if src.Partial && unbound > 0 {
			// The count is the board's own words, so the row shows it.
			gap, unboundNote = "", strconv.Itoa(unbound)+" Claude task lists are not linked to this project"
			if unbound == 1 {
				unboundNote = "1 Claude task list is not linked to this project"
			}
		}
		sourceAge := ""
		if !src.ObservedAt.IsZero() {
			sourceAge = age(m.GeneratedAt.Sub(src.ObservedAt))
		}
		row := statusSource{
			Name: sourceDisplayName(src.Name),
			Gap:  gap, Age: sourceAge,
			Alert: alert, Partial: src.Partial, Muted: src.Status == StatusDisabled || absentTool,
		}
		if (alert || src.Partial && gap != "") && !absentTool {
			// The reason is the source's own words, also for a source read
			// in part. A served board reads them from the stored snapshot,
			// which keeps public reasons only. A one-shot amq-board --html
			// reads the sources live and shows the words as read. A source
			// that is only out of date has no words of its own: its row says
			// when the board last read it.
			row.Reason = sourceWords
		}
		// A source that is degraded only by records it skipped, such as
		// history that skipped a record, gave the board what it read: it has
		// no failed read and no failure detail of its own.
		failed := alert && (src.Status != StatusDegraded || src.ReadFailed || src.Detail != "")
		stale := sourceStale(src, m.Config, m.GeneratedAt)
		row.State, row.Note = statusSourceWords(row, src.Status == StatusDisabled, absentTool, failed, stale, unboundNote)
		// The lead fact counts what the State column says.
		if row.State == "Read" {
			full++
		}
		var noStep bool
		row.Steps, noStep = ownerSteps(src)
		// A partly read source with no owner step says so in plain words.
		row.NothingToDo = noStep && src.Partial
		rows = append(rows, row)
	}
	return rows, full, total
}

// statusSourceWords says in plain words how much of a source the board read:
// a short state and the row's note, from the same case so they agree. A
// reader's own words, such as "bd not on PATH", stay in Read details.
func statusSourceWords(row statusSource, disabled, absentTool, failed, stale bool, unbound string) (state, note string) {
	switch {
	case unbound != "":
		return "Partly read", "The board read part of this source: " + unbound + "."
	case disabled:
		return "Turned off", "Turned off in the board settings."
	case absentTool:
		return "Not set up", "Not set up. Nothing failed."
	case failed:
		return "Failed", "The board could not read this source."
	case row.Partial:
		return "Partly read", "The board read part of this source."
	case stale:
		return "Out of date", "The board has not read this source recently."
	case row.Gap != "":
		return "Partly read", "The board did not read every record."
	default:
		return "Read", "Read in full."
	}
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
		fmt.Fprintf(b, "Unreleased %s: %s\n", clean(row.Repo), clean(row.description(m.GeneratedAt)))
	}
	if v.BoardPublisher != "" {
		fmt.Fprintf(b, "%s\n", v.BoardPublisher)
	}
	fmt.Fprintf(b, "%s\n", v.Machine.line(m.GeneratedAt))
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
		if sourceReadIncomplete(src, m.Config, m.GeneratedAt) {
			fmt.Fprintf(b, "Coverage %s: %s; %s\n", clean(src.Name), src.Status, sourceGap(src))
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
