package board

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

// workPage is the Work page: each Flow card in one place, in the facts the
// model holds. A place whose fact the model does not hold stays empty: the
// page prints no limit, no usual time and no word for a missing fact.
type workPage struct {
	Lead, Rest string
	// Unread says which card source the board did not read in full.
	Unread           string
	Blocked, Backlog []workCard
	Columns          []workColumn
}

type workColumn struct {
	ID, Title      string
	Count, Omitted int
	Numbered       bool
	Cards, More    []workCard
	// Notes are facts about the stage that are not cards.
	Notes []string
}

// workCard is one card. Time is the time in the stage, from the time the
// card entered it; a card with an open pull request and no such time gets the
// open age of the pull request, in words that say so, and any other card
// gets no time. Ref and Review are of the pull request that decides the
// stage. Pulls are the card's other open pull requests that have failed
// checks or requested changes. You says the card waits for the owner, and
// Cause says what a blocked card waits for.
type workCard struct {
	Headline, Ref       string
	Agent, State, Dot   string
	Stopped, You        bool
	Time, Since, Review string
	Cause               string
	Pulls               []string
}

// workShippedRows is how many shipped cards the column lists before the fold.
const workShippedRows = 4

func buildWorkPage(m Model) workPage {
	cards := m.FlowCards()
	seats := map[string][]Station{}
	for _, st := range m.Stations {
		seats[st.Handle] = append(seats[st.Handle], st)
	}
	// The unreleased summary is a line under Shipped, not a shipped card.
	summary := map[string]bool{}
	var unreleased []string
	for _, r := range m.Unreleased {
		summary[unreleasedCardID(r.Repo)] = true
		unreleased = append(unreleased, "Not released on "+clean(r.Repo)+": "+r.description(m.GeneratedAt))
	}
	byTask := map[string]Card{}
	for _, c := range cards {
		for _, it := range c.Items {
			if it.Ref.Kind == RefBead {
				byTask[it.Ref.ID] = c
			}
		}
	}
	// held are the sources that cards on the page come from.
	held := map[string]bool{}
	waitYou := 0
	stage := func(id Stage) (StageView, []workCard) {
		v := flowStageView(m.Flow, id)
		out := make([]workCard, 0, len(v.CardIDs))
		for _, key := range v.CardIDs {
			c, ok := cards[key]
			if !ok || summary[key] {
				continue
			}
			w := newWorkCard(c, seats, m.GeneratedAt)
			if id == StageBlocked {
				w.Cause = workCause(c, byTask)
			}
			if w.You {
				waitYou++
			}
			for _, it := range c.Items {
				switch it.Ref.Kind {
				case RefBead:
					held["beads"] = true
				case RefForge:
					held["github"] = true
				case RefObligation:
					held["amq"] = true
				default:
					held[it.Source] = true
				}
			}
			out = append(out, w)
		}
		return v, out
	}
	var p workPage
	inWork := 0
	for _, id := range []Stage{StageReady, StageInProgress, StageInReview, StageShipped} {
		v, list := stage(id)
		col := workColumn{ID: "work-" + string(id), Title: v.Title, Count: len(list) + v.Omitted, Omitted: v.Omitted, Numbered: id == StageReady, Cards: list}
		if id == StageShipped {
			col.Notes = unreleased
			if len(list) > workShippedRows {
				col.Cards, col.More = list[:workShippedRows], list[workShippedRows:]
			}
		} else {
			inWork += col.Count
		}
		p.Columns = append(p.Columns, col)
	}
	_, p.Blocked = stage(StageBlocked)
	// The lead counts the cards that wait for the owner among the cards in
	// work and the blocked cards, which are the cards it names.
	shown := waitYou
	_, p.Backlog = stage(StageBacklog)
	var read bool
	p.Unread, read = workUnread(m, held)
	p.Lead, p.Rest = workLead(inWork, len(p.Blocked), shown, read)
	return p
}

// workLead is the page's lead fact, from the stage counts alone. read says
// the board read each card source in full: only then can the page say that
// no card is in work.
func workLead(inWork, blocked, waitYou int, read bool) (lead, rest string) {
	switch {
	case inWork == 0 && !read:
		lead = "The board could not read every source."
	case inWork == 0:
		lead = "No card is in work."
	case inWork == 1:
		lead = "1 card is in work."
	default:
		lead = strconv.Itoa(inWork) + " cards are in work."
	}
	var parts []string
	switch {
	case blocked == 1 && inWork > 0:
		parts = append(parts, "1 more is blocked.")
	case blocked == 1:
		parts = append(parts, "1 card is blocked.")
	case blocked > 1 && inWork > 0:
		parts = append(parts, strconv.Itoa(blocked)+" more are blocked.")
	case blocked > 1:
		parts = append(parts, strconv.Itoa(blocked)+" cards are blocked.")
	}
	switch {
	case waitYou == 1 && inWork+blocked == 1:
		parts = append(parts, "It waits for you.")
	case waitYou == 1:
		parts = append(parts, "1 of these cards waits for you.")
	case waitYou > 1:
		parts = append(parts, strconv.Itoa(waitYou)+" of these cards wait for you.")
	}
	return lead, strings.Join(parts, " ")
}

// workUnreadCause says in what way the board misses cards of a source, in
// the words Health has for it, or "" when it misses none. old says that
// the cards the board holds from the source may be from an earlier read.
//
// The tracker and the forge count with any gap. A forge read whose only gap
// is the age floor of its merged and closed items misses no open card, so
// it does not count. Agent messages and the native task lists count when
// their read failed: a read that skipped a record still holds the others,
// and a task list that the project does not use is not a gap.
func workUnreadCause(m Model, src SourceView) (cause string, old bool) {
	if statusAbsentTool(src) {
		return "", false
	}
	name := sourceDisplayName(src.Name)
	switch src.Name {
	case "beads", "github":
		failed := src.ReadFailed || src.Status == StatusUnavailable || src.Status == StatusDegraded && src.Detail != ""
		stale := sourceStale(src, m.Config, m.GeneratedAt)
		gaps := src.Coverage.Truncated + src.Coverage.Skipped + src.Coverage.Unresolved
		switch {
		case failed:
			return "could not read " + name, true
		case stale && !src.Partial:
			return "has not read " + name + " recently", true
		case stale, src.Status == StatusDegraded, gaps > 0:
			return "read part of " + name, stale
		}
	case "amq", "claude-tasks", "codex-goals":
		if src.ReadFailed {
			return "could not read " + name, true
		}
	}
	return "", false
}

// workUnread is the line for the card sources that the board did not read
// in full, and says that the cards of a source with no current read may be
// older. held names the sources that cards on the page come from. read is
// false when the board misses cards of a source.
func workUnread(m Model, held map[string]bool) (note string, read bool) {
	var causes, older []string
	for _, src := range m.Sources {
		cause, old := workUnreadCause(m, src)
		if cause == "" {
			continue
		}
		causes = append(causes, cause)
		if old && held[src.Name] {
			older = append(older, sourceDisplayName(src.Name))
		}
	}
	if len(causes) == 0 {
		return "", true
	}
	note = "The board " + strings.Join(causes, " and ") + ": some cards may be missing"
	if len(older) > 0 {
		note += ", and the " + strings.Join(older, " and ") + " cards here may be from an earlier read"
	}
	return note + ".", false
}

// workCause says what a blocked card waits for, from the open blockers the
// tracker names: the title of the first card that blocks it, and whether
// that card waits for the owner. A blocker the model holds no card for is
// named by its reference. A card with no named blocker gets no words.
func workCause(c Card, byTask map[string]Card) string {
	var ids []string
	for _, it := range c.Items {
		for _, e := range it.Evidence {
			if e.Field == "open_blocker" && e.Value != "" && !slices.Contains(ids, e.Value) {
				ids = append(ids, e.Value)
			}
		}
	}
	if len(ids) == 0 {
		return ""
	}
	text := clean(ids[0])
	if b, ok := byTask[ids[0]]; ok {
		if title := strings.TrimSuffix(cleanTitle(clean(b.Title)), "."); title != "" {
			text = title
		}
		if slices.Contains(b.Flags, FlagNeedsYou) {
			text += ", which waits for you"
		}
	}
	switch n := len(ids) - 1; {
	case n == 1:
		text += ", and 1 more card"
	case n > 1:
		text += ", and " + strconv.Itoa(n) + " more cards"
	}
	return "Waits for a card: " + text + "."
}

func newWorkCard(c Card, seats map[string][]Station, now time.Time) workCard {
	w := workCard{Headline: cleanTitle(clean(c.Title))}
	w.You = c.Stage != StageShipped && slices.Contains(c.Flags, FlagNeedsYou)
	title := ""
	if plain := clean(c.Summary); plain != "" {
		// A sentence that only repeats the title is not printed twice.
		if w.Headline != "" && !strings.EqualFold(strings.TrimSuffix(plain, "."), w.Headline) {
			title = w.Headline
		}
		w.Headline = plain
	}
	id := ""
	for _, it := range c.Items {
		if it.Ref.Kind == RefBead {
			id = clean(it.Ref.ID)
			break
		}
	}
	members := cardMembers(c)
	if pull, others := stagePull(members); pull != nil {
		if n := pullNumber(*pull); n != "" {
			id = "PR #" + n
			switch {
			case others == 1:
				id += " and 1 more"
			case others > 1:
				id += " and " + strconv.Itoa(others) + " more"
			}
		}
		if words := forgeStateWords(*pull); len(words) > 0 {
			w.Review = sentenceCase(strings.Join(words, " · "))
		}
		// A pull request that does not decide the stage still shows when it
		// needs work: failed checks or requested changes.
		listed := map[Ref]bool{pull.Ref: true}
		for _, it := range members {
			if listed[it.Ref] || it.State == StateDone || ForgeType(it) != ForgePullRequest {
				continue
			}
			listed[it.Ref] = true
			if n := pullNumber(it); n != "" && (ciOf(it) == CIRed || evidenceValue(it, "reviewDecision") == "CHANGES_REQUESTED") {
				w.Pulls = append(w.Pulls, "PR #"+n+": "+strings.Join(forgeStateWords(it), " · "))
			}
		}
	}
	// The reference comes first: a long title is cut, the reference is not.
	var ref []string
	if c.Stage != StageShipped && id != "" {
		ref = append(ref, id)
	}
	if title != "" {
		ref = append(ref, title)
	}
	w.Ref = strings.Join(ref, " · ")
	if w.Headline == "" {
		w.Headline, w.Ref = w.Ref, ""
	}
	if len(c.Owners) > 0 {
		w.Agent, w.State, w.Dot, w.Stopped = workAgent(c.Owners[0], seats[c.Owners[0].Handle])
	}
	// StageSince is not printed: for a task that is not started it is the
	// last edit, so a note on the task would read as a new time in the stage.
	switch {
	case c.Stage == StageShipped && !c.StageEntered.IsZero():
		w.Time, w.Since = workAgo(now.Sub(c.StageEntered)), c.StageEntered.UTC().Format(time.RFC3339)
	case !c.StageEntered.IsZero():
		w.Time = c.Stage.Title() + " " + age(now.Sub(c.StageEntered))
	case !c.OpenedAt.IsZero():
		w.Time = "PR open " + age(now.Sub(c.OpenedAt))
	case !askedAt(c).IsZero():
		w.Time = "Asked " + workAgo(now.Sub(askedAt(c)))
	}
	return w
}

// pullNumber is a pull request's number, or "" when its reference has none.
func pullNumber(it Item) string {
	_, n, _ := strings.Cut(it.Ref.ID, "#")
	return n
}

// workAgent names a card's owner; seats are the stations with its handle.
// An agent the board has a report from gets a dot and its state word, as
// Teams words it, and a state that stops the work is marked. A handle that
// two sessions have names its session, and a card that names such a handle
// with no session gets no state: the board does not guess which one works.
func workAgent(o Owner, seats []Station) (name, state, dot string, stopped bool) {
	switch o.Kind {
	case OwnerAgent:
	case OwnerNone:
		return "", "", "", false
	case OwnerUnmapped:
		return clean(o.Display), "", "", false
	default:
		return personWords(o), "", "", false
	}
	name = clean(o.Handle)
	if o.Session != "" && len(seats) > 1 {
		name += " in " + sessionLabel(o.Session)
	}
	var st StationState
	for _, seat := range seats {
		if seat.Session == o.Session || o.Session == "" && len(seats) == 1 {
			st = seat.State
		}
	}
	switch chip := teamOrgChip(string(st)); {
	case chip == "unknown":
		return name, "", "", false
	case chip == "off" || stationNeedsLook(st):
		return name, teamStationWord(st), chip, true
	default:
		return name, teamStationWord(st), chip, false
	}
}

// workAgo is an age in the one form the page uses: "39 s ago", "3 min ago",
// "2 h ago", "3 d ago".
func workAgo(d time.Duration) string {
	if d < time.Minute {
		return strconv.Itoa(int(max(d, 0)/time.Second)) + " s ago"
	}
	return age(d) + " ago"
}
