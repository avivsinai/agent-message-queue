package board

import (
	"strconv"
	"strings"
	"time"
)

// buildViews lists the secondary views the page keeps: History alone.
// Next, Work and Backlog were slices of Flow and are gone; Requests has
// its own section, and Sources and Suggestions render outside this list.
func buildViews(m Model, now time.Time, live map[[2]string]string) []pageView {
	history := pageView{ID: "history", Title: "History", Description: "Completed, cancelled, and no longer reported tasks. Their evidence remains available; they are outside current work and next actions.", Empty: "No historical tasks recorded."}
	historical := newestCards(m.Historical)
	if omitted := len(m.Historical) - len(historical); omitted > 0 {
		history.Description += " Showing the " + strconv.Itoa(len(historical)) + " most recently updated of " + pluralize(len(m.Historical), "task") + "; " + jsonPointer + "."
	}
	for _, card := range historical {
		history.Strips = append(history.Strips, buildStrip(card, now, live))
	}
	return []pageView{history}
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
	f := pageFlow{Legend: flowLegend}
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

type pageFloor struct {
	StaleSummary string
	Counts       []pageCount
	Summary      string
	Dormant      string
	Problems     []pageProblem
	// ProblemsNote carries the not-known line when the problems cannot be
	// read off this model (a stale snapshot, a refused check); empty when
	// the rows above are the whole truth.
	ProblemsNote string
	Coverage     pageGaps
	// Unreachable is one sentence per requester project the board cannot
	// answer, above the state rules like the other coverage notes.
	Unreachable []string
	DormantBy   []string
	Sessions    []pageFloorSession
	// Agents folds the old Agents view in: the sessions with wake and
	// presence observations, then the quiet ones under one disclosure.
	Roster      []pageSession
	QuietRoster []pageSession
	QuietTitle  string
	RosterNote  string
}

type pageCount struct{ State, Glyph, Text string }

type pageProblem struct {
	Kind, KindLabel, Text, SeatID string
}

type pageFloorSession struct {
	Name, Count string
	Stations    []pageStation
}

type pageStation struct {
	ID, Key, State, Word, Glyph, Why string
	// StaleAsOf qualifies last-known plate facts with the publication age.
	// It is never a claim that the seat is currently in this state.
	StaleAsOf                                       string
	Handle, Session, Harness                        string
	Now, NowStage, NowMore, Shared                  string
	Says, Status, OlderNotes, Inbox, Activity, Wake string
	WakeReason, Foot, ActivitySource                string
	May                                             string
	WakePresence                                    bool
	Limit, LimitNote, Spend                         string
	Work                                            []string
	SharedN                                         int
	Action                                          *Action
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
		f.DormantBy = append(f.DormantBy, clean(d.Session)+": "+strconv.Itoa(d.Count))
	}
	for _, u := range m.UnreachableRequesters {
		f.Unreachable = append(f.Unreachable, unreachableRequesterSentence(u))
	}
	for _, p := range floorProblems(m, now, &f.ProblemsNote) {
		f.Problems = append(f.Problems, pageProblem{
			Kind: string(p.Kind), KindLabel: problemLabel(p.Kind), Text: clean(p.Text),
			SeatID: seatPlateID(m, p),
		})
	}
	cards := m.FlowCards()
	for _, st := range m.Stations {
		if n := len(f.Sessions); n == 0 || f.Sessions[n-1].Name != clean(st.Session) {
			f.Sessions = append(f.Sessions, pageFloorSession{Name: clean(st.Session)})
		}
		sum := summarizeStation(st, cards, m.Config, now)
		key := st.Session + "/" + st.Handle
		ps := pageStation{
			ID: stationPlateID(st.Session, st.Handle), Key: clean(key),
			State: string(st.State), Word: st.State.Title(), Glyph: st.State.Glyph(), Why: clean(st.StateWhy),
			Handle: clean(st.Handle), Session: clean(st.Session), Harness: sum.Harness,
			Now: sum.Now, NowStage: sum.NowStage, NowMore: sum.NowMore, Shared: sum.Shared,
			Says: sum.Says, Status: sum.Status, OlderNotes: sum.Older, Inbox: sum.Inbox,
			Activity: sum.Activity, Wake: sum.Wake, May: sum.May,
			WakeReason: clean(st.Wake.Reason), LimitNote: sum.Limit, Spend: sum.Spend,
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
		if a, ok := MessageAgent(st.Session, st.Handle); ok {
			ps.Action = &a
		}
		last := &f.Sessions[len(f.Sessions)-1]
		last.Stations = append(last.Stations, ps)
	}
	for i := range f.Sessions {
		f.Sessions[i].Count = pluralize(len(f.Sessions[i].Stations), "seat")
	}
	f.Coverage = coverageGaps(m.Sources, func(source SourceView) bool { return source.Name == "amq" })
	return f
}
