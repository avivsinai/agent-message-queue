package board

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type pageHistory struct {
	Description, Empty string
	Strips             []pageStrip
}

func historyPage(p *pageData, m Model) any {
	return buildHistoryPage(m, m.GeneratedAt, p.live)
}

func buildHistoryPage(m Model, now time.Time, live map[[2]string]string) pageHistory {
	history := pageHistory{Description: "Completed, cancelled, and no longer reported tasks. Their evidence remains available; they are outside current work and next actions.", Empty: "No historical tasks recorded."}
	historical := newestCards(m.Historical)
	if omitted := len(m.Historical) - len(historical); omitted > 0 {
		history.Description += " Showing the " + strconv.Itoa(len(historical)) + " most recently updated of " + pluralize(len(m.Historical), "task") + "; " + jsonPointer + "."
	}
	for _, card := range historical {
		history.Strips = append(history.Strips, buildStrip(card, now, live))
	}
	return history
}

// coverageGaps lists the sources a view rests on that were not fully read.
func coverageGaps(sources []SourceView, relevant func(SourceView) bool) pageGaps {
	var gaps pageGaps
	for _, source := range sources {
		if source.Status == StatusDisabled || source.Status == StatusOK && !source.Partial || !relevant(source) {
			continue
		}
		gaps = append(gaps, sourceGap(source))
	}
	return gaps
}

type pageFlow struct {
	Legend   string
	Coverage pageGaps
	Stages   []pageStage
	Dispatch projectDispatchPage
	History  pageHistory
	// Attention is the one line that says what waits on the owner and
	// links to the Inbox; it replaces the Needs you tiles and the unread
	// gates.
	Attention pageAttention
}

// pageAttention is the Flow attention line: the same number as the Inbox
// headline and the navigation count, plus the age of the oldest item.
type pageAttention struct {
	Count     int
	Blocking  int
	Oldest    string
	InboxLink string
	// View is the board view the link opens: every link to a view carries
	// data-view-link so the navigation handler opens it at the top.
	View string
}

type pageStage struct {
	ID, Title, Empty, More string
	Count                  int
	Cards                  []pageStrip
}

var stageEmpty = map[Stage]string{
	StageBacklog:    "No open work without an owner.",
	StageReady:      "Nothing is assigned and waiting to start.",
	StageInProgress: "No work is marked started. Tracker state does not prove a running worker.",
	StageInReview:   "No open pull request is ready for review.",
	StageBlocked:    "Nothing blocked.",
	StageShipped:    "Nothing finished recently. Older work is in History.",
}

// buildFlowPage renders Flow: one column per stage, with one attention line
// that links to the Inbox, where what waits on the owner lives.
func buildFlowPage(m Model, now time.Time, live map[[2]string]string, inboxLink func(string) string) pageFlow {
	f := pageFlow{Legend: flowLegend, Dispatch: buildProjectDispatchPage(m), History: buildHistoryPage(m, now, live)}
	cards := m.FlowCards()
	for _, v := range m.Flow {
		st := pageStage{ID: string(v.ID), Title: v.Title, Count: len(v.CardIDs) + v.Omitted, Empty: stageEmpty[v.ID]}
		for _, id := range v.CardIDs {
			c := cards[id]
			s := flowStrip(c, now, live)
			st.Cards = append(st.Cards, s)
		}
		if v.Omitted > 0 {
			st.More = "+" + strconv.Itoa(v.Omitted) + " older shipped"
		}
		f.Stages = append(f.Stages, st)
	}
	f.Attention = pageAttention{Count: len(m.Inbox.Items), InboxLink: inboxLink(""), View: "inbox"}
	for _, it := range m.Inbox.Items {
		if it.Blocking {
			f.Attention.Blocking++
		}
	}
	if len(m.Inbox.Items) > 0 {
		oldest := m.Inbox.Items[0].Since
		for _, it := range m.Inbox.Items {
			if it.Since.Before(oldest) {
				oldest = it.Since
			}
		}
		if !oldest.IsZero() {
			f.Attention.Oldest = age(now.Sub(oldest))
		}
	}
	f.Coverage = coverageGaps(m.Sources, func(SourceView) bool { return true })
	return f
}

func flowStrip(c Card, now time.Time, live map[[2]string]string) pageStrip {
	s := buildStrip(c, now, live)
	sum := summarizeFlow(c, now)
	s.Stage, s.StageID, s.StageAge = c.Stage.Title(), string(c.Stage), clean(sum.Age)
	s.PR, s.CI, s.CIText = clean(sum.PR), string(c.CI), sum.CI
	s.Facts = c.Facts
	s.PartOf = partOfWords(c)
	s.NamesBead = clean(sum.Names)
	s.NeedsYou = sum.NeedsYou
	s.Owner = clean(sum.Owner)
	s.Door = sum.Door
	if bc := cardBeadConvention(c); bc != nil {
		s.MissingBeadFacts = bc.Missing
		if s.Summary == "" && bc.PlainLine != "" {
			s.Summary = clean(bc.PlainLine)
		}
	}
	if !c.OpenedAt.IsZero() {
		s.Opened = "open " + age(now.Sub(c.OpenedAt))
	}
	s.CardAge = s.StageAge
	if sum.Age == "age unknown" && s.Opened != "" {
		s.CardAge = s.Opened
	}
	switch {
	case s.SinceAt != "":
		s.Waited = s.Since + " ago"
	case sum.Age != "age unknown":
		s.Waited = s.StageAge + " in stage"
	case s.Opened != "":
		s.Waited = s.Opened
	default:
		s.Waited = "age unknown"
	}
	if c.Authority == "" {
		s.TaskID = ""
	}
	return s
}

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
	Coverage  pageGaps
	// Unreachable is one sentence per requester project the board cannot
	// answer, above the state rules like the other coverage notes.
	Unreachable        []string
	DormantBy          []string
	Sessions           []pageFloorSession
	RemovableWorktrees []pageRemovableWorktree
	// Agents folds the old Agents view in: the sessions with wake and
	// presence observations, then the quiet ones under one disclosure.
	Roster      []pageSession
	QuietRoster []pageSession
	QuietTitle  string
	RosterNote  string
}

type pageCount struct {
	State string `json:"state"`
	Glyph string `json:"glyph"`
	Text  string `json:"text"`
}

type pageProblem struct {
	Kind, KindLabel, Text, SeatID, Detail string
}

type pageRemovableWorktree struct {
	Label, Seat, Command, Reason string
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
	ID, Key, State, Word, Glyph, Why string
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

func sourceDisplayName(name string) string {
	switch name {
	case "github":
		return "GitHub"
	case "amq":
		return "AMQ"
	case "beads":
		return "Beads"
	case "claude-tasks":
		return "Claude tasks"
	case "codex-goals":
		return "Codex goals"
	case "usage":
		return "Usage"
	default:
		cleaned := clean(name)
		if cleaned == "" {
			return "Source"
		}
		return sentenceCase(cleaned)
	}
}

func buildFloorProblem(m Model, p Problem, now time.Time) pageProblem {
	row := pageProblem{
		Kind:      string(p.Kind),
		KindLabel: problemLabel(p.Kind),
		Text:      clean(p.Text),
		SeatID:    seatPlateID(m, p),
	}
	if p.Kind != ProblemSourceFailed {
		return row
	}
	var src SourceView
	found := false
	for _, s := range m.Sources {
		if s.Name == p.Source {
			src = s
			found = true
			break
		}
	}
	row.Text = sourceDisplayName(p.Source) + " could not be read"
	if found && !src.ObservedAt.IsZero() {
		row.Text += ", " + age(now.Sub(src.ObservedAt)) + " ago"
	}
	detail := clean(p.Text)
	if found {
		if gap := clean(sourceGap(src).Gap); gap != "" {
			detail = gap
		}
		if !src.ObservedAt.IsZero() {
			detail = "Checked " + src.ObservedAt.UTC().Format(time.RFC3339) + ": " + detail
		}
	}
	row.Detail = detail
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
// session, the state counts, and the dormant mailboxes.
func buildFloorPage(m Model, now time.Time) pageFloor {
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
	for i, p := range allProblems {
		row := buildFloorProblem(m, p, now)
		if i < floorProblemLimit {
			f.Problems = append(f.Problems, row)
		} else {
			f.MoreProblems = append(f.MoreProblems, row)
		}
	}
	var setupKeys []string
	cards := m.FlowCards()
	for _, st := range m.Stations {
		if n := len(f.Sessions); n == 0 || f.Sessions[n-1].Name != clean(sessionLabel(st.Session)) {
			f.Sessions = append(f.Sessions, pageFloorSession{Name: clean(sessionLabel(st.Session)), Session: st.Session, Anchor: floorSessionAnchor(st.Session)})
		}
		sum := summarizeStation(st, cards, m.Config, now)
		key := st.Session + "/" + st.Handle
		ps := pageStation{
			ID: stationPlateID(st.Session, st.Handle), Key: clean(key),
			State: string(st.State), Word: st.State.Title(), Glyph: st.State.Glyph(), Why: clean(st.StateWhy),
			Handle: clean(st.Handle), Session: clean(sessionLabel(st.Session)), Harness: sum.Harness, OwnerSendSession: st.Session,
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
	for _, wt := range m.RemovableWorktrees {
		f.RemovableWorktrees = append(f.RemovableWorktrees, pageRemovableWorktree{
			Label:   clean(wt.Label),
			Seat:    clean(wt.Seat),
			Command: clean(wt.RemoveCommand),
			Reason:  clean(wt.RemoveReason),
		})
	}
	for i := range f.Sessions {
		f.Sessions[i].Count = pluralize(len(f.Sessions[i].Stations), "seat")
	}
	f.Coverage = coverageGaps(m.Sources, func(source SourceView) bool { return source.Name == "amq" })
	return f
}

func projectFactsSourceNote(localModels bool) string {
	if localModels {
		return "Lower seat costs use account facts and status lines; By model uses local history."
	}
	return "Without local-history totals, lower seat/model costs use account facts and status lines."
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
	if window != "" && usage != nil {
		cost.Quotas = quotaItems(usage.Accounts, m.GeneratedAt)
	}
	cost.WindowNotice = notice
	cost.Machine = buildMachineHistoryPage(m)
	if window != "" && m.MachineHistory != nil && m.MachineHistory.Enabled {
		cost.ProjectSource = projectFactsSourceNote(cost.Machine.ShowTotals)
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
			text := accountName(a.Key) + ": other sessions (" + otherCount(a) + "): " + spendLine(a.Other, m.GeneratedAt, false)
			if a.Detail != "" {
				text += " · " + a.Detail
			}
			cost.OtherSessions = append(cost.OtherSessions, clean(text))
		}
	}
	return cost
}
