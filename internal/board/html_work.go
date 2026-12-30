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
	Lead, Rest       string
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

// workCard is one card. Time is the time in the stage; for a card whose
// stage time the model does not hold it is the open age of the pull request,
// in words that say so.
type workCard struct {
	Headline, Ref       string
	Agent, State, Dot   string
	Stopped             bool
	Time, Since, Review string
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
	stage := func(id Stage) (StageView, []workCard) {
		v := flowStageView(m.Flow, id)
		out := make([]workCard, 0, len(v.CardIDs))
		for _, key := range v.CardIDs {
			if c, ok := cards[key]; ok && !summary[key] {
				out = append(out, newWorkCard(c, seats, m.GeneratedAt))
			}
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
	_, p.Backlog = stage(StageBacklog)
	blocked, list := stage(StageBlocked)
	p.Blocked = list
	waitYou := 0
	for _, key := range blocked.CardIDs {
		if slices.Contains(cards[key].Flags, FlagNeedsYou) {
			waitYou++
		}
	}
	p.Lead, p.Rest = workLead(inWork, len(p.Blocked), waitYou)
	return p
}

// workLead is the page's lead fact, from the stage counts alone.
func workLead(inWork, blocked, waitYou int) (lead, rest string) {
	switch inWork {
	case 0:
		lead = "No card is in work."
	case 1:
		lead = "1 card is in work."
	default:
		lead = strconv.Itoa(inWork) + " cards are in work."
	}
	if blocked == 0 {
		return lead, ""
	}
	rest = strconv.Itoa(blocked)
	if inWork > 0 {
		rest += " more"
	}
	switch {
	case blocked == 1 && waitYou == 1:
		rest += " is blocked, and it waits for you."
	case blocked == 1:
		rest += " is blocked."
	case waitYou == 1:
		rest += " are blocked, and 1 of those waits for you."
	case waitYou > 1:
		rest += " are blocked, and " + strconv.Itoa(waitYou) + " of those wait for you."
	default:
		rest += " are blocked."
	}
	return lead, rest
}

func newWorkCard(c Card, seats map[string][]Station, now time.Time) workCard {
	w := workCard{Headline: cleanTitle(clean(c.Title))}
	var ref []string
	if plain := clean(c.Summary); plain != "" {
		// A sentence that only repeats the title is not printed twice.
		if w.Headline != "" && !strings.EqualFold(strings.TrimSuffix(plain, "."), w.Headline) {
			ref = append(ref, w.Headline)
		}
		w.Headline = plain
	}
	id := ""
	for _, it := range c.Items {
		if it.Ref.Kind == RefBead && id == "" {
			id = clean(it.Ref.ID)
		}
		if it.Ref.Kind != RefForge || it.State == StateDone || ForgeType(it) != ForgePullRequest {
			continue
		}
		if _, n, ok := strings.Cut(it.Ref.ID, "#"); ok {
			id = "PR #" + n
		}
		if words := forgeStateWords(it); c.Stage == StageInReview && len(words) > 0 {
			w.Review = sentenceCase(strings.Join(words, " · "))
		}
		break
	}
	if c.Stage != StageShipped && id != "" {
		ref = append(ref, id)
	}
	w.Ref = strings.Join(ref, " · ")
	if w.Headline == "" {
		w.Headline, w.Ref = w.Ref, ""
	}
	if len(c.Owners) > 0 {
		w.Agent, w.State, w.Dot, w.Stopped = workAgent(c.Owners[0], seats[c.Owners[0].Handle])
	}
	switch {
	case c.Stage == StageShipped && !c.StageSince.IsZero():
		w.Time, w.Since = workAgo(now.Sub(c.StageSince)), c.StageSince.UTC().Format(time.RFC3339)
	case !c.StageSince.IsZero():
		w.Time = c.Stage.Title() + " " + age(now.Sub(c.StageSince))
	case !c.OpenedAt.IsZero():
		w.Time = "PR open " + age(now.Sub(c.OpenedAt))
	}
	return w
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
