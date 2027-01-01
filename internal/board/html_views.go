package board

import (
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// floorProblemLimit caps visible problem rows on the HTML Floor view;
	// remaining rows sit in one closed disclosure, while text and check stay uncapped.
	floorProblemLimit    = 5
	floorSetupNoteDOMID  = "floor-not-measured-note"
	usageHomesConfigBase = "usage.homes."
)

type pageFloor struct {
	StaleSummary string
	Counts       []pageCount
	Summary      string
	Dormant      string
	Problems     []pageProblem
	MoreProblems []pageProblem
	// ProblemsNote carries the not-known line when the problems cannot be
	// read off this model (a stale snapshot, a refused check); empty when
	// the rows above are the whole truth.
	ProblemsNote string
	// SetupNote states the usage.homes setup paragraph once above the plates
	// when any Not measured seat lacks a session in the folders the board reads.
	SetupNote string
	// Unreachable is one sentence per requester project the board cannot
	// answer, above the state rules like the other coverage notes.
	Unreachable []string
	DormantBy   []string
	Sessions    []pageFloorSession
}

type pageCount struct {
	State string `json:"state"`
	Glyph string `json:"glyph"`
	Text  string `json:"text"`
}

type pageProblem struct {
	Kind, KindLabel, Text, SeatID, Detail string
	// Command is the lead's remedy. The page copies it and never shows it.
	Command string
	// Manual is the plain sentence for a remedy the board cannot copy
	// whole, because it needs a detail such as a reason or a choice.
	Manual string
	// TeamsLink links the row to Teams: it names a seat and the page has Teams.
	TeamsLink bool
}

// pageRemovableWorktree is one removable worktree as the page names it: its
// own folder name, never a path, a private id or a hash. Command is copied,
// never shown; without one the page copies the command that lists worktrees.
type pageRemovableWorktree struct {
	Name, Seat, Command string
}

// pageRemovableWorktrees is the model's removable worktrees as Health lists them.
func pageRemovableWorktrees(m Model) []pageRemovableWorktree {
	names := worktreeFolderNames(m.RemovableWorktrees)
	rows := make([]pageRemovableWorktree, 0, len(names))
	for i, wt := range m.RemovableWorktrees {
		rows = append(rows, pageRemovableWorktree{Name: clean(names[i]), Seat: clean(wt.Seat), Command: clean(wt.RemoveCommand)})
	}
	return rows
}

// worktreeFolderNames names each worktree by the last folder of its public
// label, without the label's hash suffix. Two worktrees with one folder name
// add their parent folder in words. A private folder name stays unnamed.
func worktreeFolderNames(worktrees []RemovableWorktree) []string {
	names, parents := make([]string, len(worktrees)), make([]string, len(worktrees))
	seen := map[string]int{}
	for i, wt := range worktrees {
		label, _, _ := strings.Cut(wt.Label, " · ")
		names[i], parents[i] = path.Base(label), path.Dir(label)
		if strings.Contains(names[i], "container:") {
			names[i] = "Folder with a private name"
		}
		seen[names[i]]++
	}
	for i := range names {
		if seen[names[i]] > 1 && parents[i] != "." && !strings.Contains(parents[i], "container:") {
			names[i] += " in " + path.Base(parents[i])
		}
	}
	return names
}

type pageFloorSession struct {
	Name, Count string
	Session     string
	// Anchor is the group heading's id and the section's aria-labelledby.
	// A session name is a valid fragment already; an empty one is not, and
	// the unnamed base-root group must never collide with a session called
	// "base". A leading '-' is not a valid session name, so floor--base is
	// reserved.
	Anchor   string
	Stations []pageStation
}

type pageStation struct {
	ID, Key, State, Glyph, Why string
	// SetupNoteID links a Not measured plate face to the single Floor setup note
	// while Why keeps the full reason inside its side sheet.
	SetupNoteID string
	// StaleAsOf qualifies last-known plate facts with the publication age.
	// It is never a claim that the seat is currently in this state.
	StaleAsOf                                                               string
	Handle, Session, Harness                                                string
	Now, NowStage, NowMore, Shared                                          string
	Says, Status, HookLine, DoorbellLine, OlderNotes, Inbox, Activity, Wake string
	Foot, ActivitySource                                                    string
	May                                                                     string
	WakePresence                                                            bool
	Limit, LimitNote, Spend                                                 string
	Work                                                                    []string
	SharedN                                                                 int
	Action                                                                  *Action
	InspectAction                                                           *Action
	OwnerSendSession                                                        string
	// OwnerSend authorizes only base-root handles. Named-session plates retain
	// MessageAgent's copy-only command through Action.
	OwnerSend bool
}

// sourceDisplayName is the name a page shows for a source. A source key
// such as "amq-history" never shows: a key the board does not know becomes
// words, and an external provider shows its own name.
func sourceDisplayName(name string) string {
	switch name {
	case "github":
		return "GitHub"
	case "amq":
		return "AMQ"
	case "amq-history":
		return "Message history"
	case "beads":
		return "Beads"
	case "claude-tasks":
		return "Claude tasks"
	case "codex-goals":
		return "Codex goals"
	case "usage":
		return "Usage"
	case "board-state":
		return "Board snapshot"
	case "board-collector":
		return "Data collection"
	case "board-capacity":
		return "Board size limit"
	case "board-watcher":
		return "File watcher"
	}
	words := strings.Join(strings.FieldsFunc(clean(strings.TrimPrefix(name, "ext:")), func(r rune) bool {
		return r == '-' || r == '_' || r == ':' || unicode.IsSpace(r)
	}), " ")
	r, n := utf8.DecodeRuneInString(words)
	if r == utf8.RuneError {
		return "Source"
	}
	return string(unicode.ToUpper(r)) + words[n:]
}

// fixPlaceholder finds a <word> placeholder in a remedy command. Copying
// such a command would run it with the placeholder as the value.
var fixPlaceholder = regexp.MustCompile(`<[A-Za-z][A-Za-z0-9-]*>`)

// pageProblemLabel says a problem kind in the page's words: an agent, and
// what the owner sees of a wake. The text face keeps problemLabel.
var pageProblemLabel = strings.NewReplacer("Stalled seat", "Stalled agent", "Silent seat", "Silent agent",
	"Seat at limit", "Agent at limit", "Dead wake", "Gets no messages")

func buildFloorProblem(m Model, p Problem, now time.Time) pageProblem {
	row := pageProblem{
		Kind:      string(p.Kind),
		KindLabel: pageProblemLabel.Replace(problemLabel(p.Kind)),
		Text:      clean(p.plainWords()),
		Command:   p.fix,
		Manual:    p.manual,
		SeatID:    seatPlateID(m, p),
	}
	if fixPlaceholder.MatchString(p.fix) {
		row.Command = ""
		if row.Manual == "" {
			row.Manual = "The coordinator fixes this with a command that needs details only they have."
		}
	}
	if p.Kind != ProblemSourceFailed {
		return row
	}
	var src SourceView
	for _, s := range m.Sources {
		if s.Name == p.Source {
			src = s
			break
		}
	}
	// The reader's own failure words stay in the text face: the page names
	// the source and when the board last checked it.
	row.Text = sourceDisplayName(p.Source) + " could not be read"
	if !src.ObservedAt.IsZero() {
		row.Text += ", " + age(now.Sub(src.ObservedAt)) + " ago"
		row.Detail = "Checked " + clockWords(src.ObservedAt) + "."
	}
	return row
}

// notMeasuredSetupKey extracts the usage.homes.<provider> key from a
// Not measured seat's folder-setup reason, or "" for other reasons.
func notMeasuredSetupKey(st Station) string {
	if st.State != StationNotMeasured {
		return ""
	}
	_, rest, ok := strings.Cut(st.StateWhy, usageHomesConfigBase)
	if !ok {
		return ""
	}
	provider, _, _ := strings.Cut(rest, " ")
	provider = strings.TrimRight(provider, ".,;:")
	if provider == "" {
		return ""
	}
	return usageHomesConfigBase + provider
}

func notMeasuredSetupNote(keys []string) string {
	if len(keys) == 0 {
		return ""
	}
	var joined string
	switch len(keys) {
	case 1:
		joined = keys[0]
	case 2:
		joined = keys[0] + " or " + keys[1]
	default:
		joined = strings.Join(keys[:len(keys)-1], ", ") + ", or " + keys[len(keys)-1]
	}
	return "Not measured seats: no session was found in the folders the board reads. If a harness keeps sessions in another folder, add that folder under " + joined + " in the user board file."
}

// buildFloorPage renders the Floor: one plate per station under its
// session, the state counts, and the dormant mailboxes. cards is
// m.FlowCards(), built once by the caller.
func buildFloorPage(m Model, now time.Time, cards map[string]Card) pageFloor {
	states, dormant := floorCounts(m)
	f := pageFloor{Summary: "No seat has recent evidence.", StaleSummary: "Last-known seats, by session.", Dormant: dormant}
	if len(states) > 0 {
		f.Summary = "Agent seats with recent evidence, by session."
	}
	if m.Stale {
		f.Summary = "Last-known seats, by session."
	}
	n := map[StationState]int{}
	for _, st := range m.Stations {
		n[st.State]++
	}
	for _, state := range StationStates {
		if n[state] > 0 {
			f.Counts = append(f.Counts, pageCount{State: string(state), Glyph: state.Glyph(), Text: strconv.Itoa(n[state]) + " " + strings.ToLower(state.Title())})
		}
	}
	for _, d := range m.Dormant {
		f.DormantBy = append(f.DormantBy, clean(sessionLabel(d.Session))+": "+strconv.Itoa(d.Count))
	}
	for _, u := range m.UnreachableRequesters {
		f.Unreachable = append(f.Unreachable, unreachableRequesterSentence(u))
	}
	allProblems := floorProblems(m, now, &f.ProblemsNote)
	f.ProblemsNote = pageProblemsNote(f.ProblemsNote)
	for i, p := range allProblems {
		row := buildFloorProblem(m, p, now)
		if i < floorProblemLimit {
			f.Problems = append(f.Problems, row)
		} else {
			f.MoreProblems = append(f.MoreProblems, row)
		}
	}
	var setupKeys []string
	for _, st := range m.Stations {
		if n := len(f.Sessions); n == 0 || f.Sessions[n-1].Name != clean(sessionLabel(st.Session)) {
			f.Sessions = append(f.Sessions, pageFloorSession{Name: clean(sessionLabel(st.Session)), Session: st.Session, Anchor: floorSessionAnchor(st.Session)})
		}
		sum := summarizeStation(st, cards, m.Config, now)
		key := st.Session + "/" + st.Handle
		ps := pageStation{
			ID: stationPlateID(st.Session, st.Handle), Key: clean(key),
			State: string(st.State), Glyph: st.State.Glyph(), Why: clean(st.StateWhy),
			Handle: clean(st.Handle), Session: clean(sessionLabel(st.Session)), Harness: pageHarnessLabel(st.Harness), OwnerSendSession: st.Session,
			Now: sum.Now, NowStage: sum.NowStage, NowMore: sum.NowMore, Shared: sum.Shared,
			Says: sum.Says, Status: sum.Status, HookLine: sum.HookLine, DoorbellLine: sum.DoorbellLine, OlderNotes: sum.Older, Inbox: sum.Inbox,
			Activity: sum.Activity, Wake: st.Wake.line(st.Wake.Reason), May: sum.May,
			LimitNote: sum.Limit, Spend: sum.Spend,
		}
		if setupKey := notMeasuredSetupKey(st); setupKey != "" {
			if !slices.Contains(setupKeys, setupKey) {
				setupKeys = append(setupKeys, setupKey)
			}
			ps.SetupNoteID = floorSetupNoteDOMID
		}
		ps.StaleAsOf = "as of " + m.PublishedAt.Local().Format("Jan 2, 15:04 MST")
		ps.SharedN = st.HandleSessions
		ps.ActivitySource = st.ActivitySource
		ps.WakePresence = st.Wake.Live && st.ActivitySource == ""
		ps.Foot = sum.Wake
		if st.State != StationWorking {
			ps.Foot += " · " + sum.Activity
		}
		if st.Limit != nil {
			ps.Limit = clean(limitWhy(*st.Limit, now))
		}
		for _, id := range st.Now {
			c := cards[id]
			title := cleanTitle(c.Title)
			if title == "" {
				title = clean(id)
			}
			ps.Work = append(ps.Work, c.Stage.Title()+": "+title)
		}
		if a, ok := MessageAgent(m.BaseRoot, st.Session, st.Handle); ok {
			ps.Action = &a
			ps.OwnerSend = st.Session == "" && st.Handle != reservedHuman
		}
		if sum.DoorbellLine != "" {
			if a, ok := WakeCheck(filepath.Join(m.BaseRoot, st.Session), st.Session, st.Handle); ok {
				ps.InspectAction = &a
			}
		}
		last := &f.Sessions[len(f.Sessions)-1]
		last.Stations = append(last.Stations, ps)
	}
	f.SetupNote = notMeasuredSetupNote(setupKeys)
	for i := range f.Sessions {
		f.Sessions[i].Count = pluralize(len(f.Sessions[i].Stations), "seat")
	}
	return f
}

// projectFactsSourceNote is the released source note of --view cost.
func projectFactsSourceNote(localModels bool) string {
	if localModels {
		return "Lower seat costs use account facts and status lines; By model uses local history."
	}
	return "Without local-history totals, lower seat/model costs use account facts and status lines."
}

// pageProjectFactsNote says which figures count this project's agents when
// the machine total is on the same page.
func pageProjectFactsNote(localModels bool, scope string) string {
	if localModels {
		return "This project: By agent counts its agents; By model counts all usage on " + scope + "."
	}
	return "This project: By agent and By model count its agents."
}

// withoutProjectModelFacts is only for faces already showing local-history
// models. It leaves the published usage facts and their JSON projection intact.
func withoutProjectModelFacts(u *UsageView) *UsageView {
	if u == nil {
		return nil
	}
	v := *u
	v.FleetModels = nil
	v.Accounts = make([]AccountUsage, len(u.Accounts))
	for i, account := range u.Accounts {
		account.Models = nil
		v.Accounts[i] = account
	}
	return &v
}

func costViewPage(p *pageData, m Model) any {
	window := m.historyWindow
	if window == "" && m.MachineHistory != nil && m.MachineHistory.Enabled {
		window = m.MachineHistory.Window
	}
	usage, notice := costViewUsage(m.Usage, window)
	cost := buildCostPage(usage, m.GeneratedAt)
	cost.Outcomes = modelsViewPage(m)
	cost.WindowNotice = notice
	cost.Machine = buildMachineHistoryPage(m)
	if window != "" && m.MachineHistory != nil && m.MachineHistory.Enabled && cost.HasUsage {
		cost.ProjectSource = pageProjectFactsNote(cost.Machine.ShowTotals, cost.Machine.Scope)
	}
	if notice != "" {
		cost.Headline = ""
	}
	// Limit and fleet disclosures belong under their Cost table, not Floor.
	cost.Fleet = p.Fleet
	// The Limits table holds each account limit once. This disclosure keeps
	// fleet totals and other-session coverage that the table does not carry.
	if m.Usage != nil && len(m.Usage.Fleet) > 0 {
		for _, a := range m.Usage.Accounts {
			if a.OtherSessions == 0 {
				continue
			}
			// The page names the account without its key or home path.
			text := accountPageName(a, m.Usage.Accounts) + ": other sessions (" + otherCount(a) + "): " + spendLine(a.Other, m.GeneratedAt)
			if a.Detail != "" {
				text += " · " + a.Detail
			}
			cost.OtherSessions = append(cost.OtherSessions, clean(text))
		}
	}
	return cost
}
