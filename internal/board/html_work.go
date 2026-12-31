package board

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// workPage is the Work page: each Flow card in one place, in the facts the
// model holds. A place whose fact the model does not hold stays empty: the
// page prints no limit, no usual time and no word for a missing fact.
type workPage struct {
	Lead, Rest string
	// Unread says which card source the board did not read in full.
	Unread string
	// Why says, when no card is in work, which source gives no card.
	Why     []string
	Blocked []workBlocked
	Backlog []workCard
	// BlockedOmit and BacklogOmit say how many cards the lists leave out;
	// BlockedCount and BacklogCount count those cards too.
	BlockedOmit, BacklogOmit   string
	BlockedCount, BacklogCount int
	Columns                    []workColumn
	// NoCard is the work that no task records. It is above the columns
	// when no card is in work, and below them when cards are.
	NoCard      []workNoCard
	NoCardFirst bool
	NoCardNote  string
	// Done is the second tab: each shipped card of the window, newest
	// first. DoneWords says the window, or that no card shipped in it.
	Done                []workCard
	DoneCount           int
	DoneWords, DoneOmit string
	DoneNotes           []string
	// ShippedFloor ends the Shipped column and the Done list when the
	// forge read does not reach the whole window: it says from when on the
	// merged pull requests are read.
	ShippedFloor string
}

type workColumn struct {
	ID, Title string
	Count     int
	Numbered  bool
	Cards     []workCard
	// Notes are facts about the stage that are not cards. Omit says how
	// many cards the list leaves out, Empty says what puts a card in a
	// stage that has none, and All is the link to the full list in Done.
	Notes            []string
	Omit, Empty, All string
}

// workBlocked is a blocked card with what it waits for. Label and Text are
// empty when the model holds no cause. ForYou says the wait is for the
// owner, and Answer that the Inbox holds the item to answer.
type workBlocked struct {
	workCard
	Label, Text    string
	ForYou, Answer bool
}

// workNoCard is an agent that works on something no task records: a request
// it holds, or a run with no card.
type workNoCard struct {
	Agent, State, Dot string
	Stopped           bool
	Request, Time     string
}

// workCard is one card. Time is the time in the stage, from the time the
// card entered it; a card with an open pull request and no such time gets the
// open age of the pull request, in words that say so, and any other card
// gets no time. Ref and Review are of the pull request that decides the
// stage. Pulls are the card's other open pull requests that have failed
// checks or requested changes. You says the card waits for the owner, and
// Inbox that the Inbox holds the item to answer.
type workCard struct {
	Headline, Ref       string
	Agent, State, Dot   string
	Stopped, You, Inbox bool
	Time, Since, Review string
	Pulls               []string
}

// workShippedRows is how many shipped cards the column lists; Done has all.
const workShippedRows = 4

// buildWorkPage builds the Work page. inboxLink says the page has an Inbox
// to link to.
func buildWorkPage(m Model, inboxLink bool) workPage {
	cards := m.FlowCards()
	now := m.GeneratedAt
	seats := map[string][]Station{}
	for _, st := range m.Stations {
		seats[st.Handle] = append(seats[st.Handle], st)
	}
	// The unreleased summary is a line under Shipped, not a shipped card.
	summary := map[string]bool{}
	var unreleased []string
	for _, r := range m.Unreleased {
		summary[unreleasedCardID(r.Repo)] = true
		unreleased = append(unreleased, "Not released on "+clean(r.Repo)+": "+r.description(now))
	}
	byTask := map[string]Card{}
	for _, c := range cards {
		for _, it := range c.Items {
			if it.Ref.Kind == RefBead {
				byTask[it.Ref.ID] = c
			}
		}
	}
	inbox := map[string]bool{}
	if inboxLink {
		for _, it := range m.Inbox.Items {
			inbox[it.ID] = true
		}
	}
	var p workPage
	// held are the sources that cards on the page come from; known are the
	// sources of every card the board holds, also a finished one that is
	// older than the Shipped window and so on no list.
	held, known := map[string]bool{}, map[string]bool{}
	mark := func(set map[string]bool, c Card) {
		for _, it := range c.Items {
			set[it.Source] = true
			switch it.Ref.Kind {
			case RefBead:
				set["beads"] = true
			case RefForge:
				set["github"] = true
			}
		}
	}
	for key, c := range cards {
		if !summary[key] && !messageOnlyCard(c) {
			mark(known, c)
		}
	}
	// A request that no task records is not a card of a stage: it goes to
	// the list of work without a card.
	var requests []Card
	stage := func(id Stage) (StageView, []Card) {
		v := flowStageView(m.Flow, id)
		out := make([]Card, 0, len(v.CardIDs))
		for _, key := range v.CardIDs {
			c, ok := cards[key]
			switch {
			case !ok || summary[key]:
			case messageOnlyCard(c):
				requests = append(requests, c)
			default:
				mark(held, c)
				out = append(out, c)
			}
		}
		return v, out
	}
	// The lead counts the cards that wait for the owner among the cards in
	// work and the blocked cards, which are the cards it names.
	waitYou := 0
	faces := func(list []Card, count bool) []workCard {
		out := make([]workCard, 0, len(list))
		for _, c := range list {
			w := newWorkCard(c, seats, now)
			w.Inbox = w.You && inbox[c.ID]
			if w.You && count {
				waitYou++
			}
			out = append(out, w)
		}
		return out
	}
	window := workWindow(m.Config.ShippedWindow)
	empty := map[Stage]string{
		StageReady:      "A task that has an agent and has not started.",
		StageInProgress: "A task that its agent started.",
		StageInReview:   "A task with an open pull request.",
		StageShipped:    "A task that was finished" + window + ".",
	}
	inWork := 0
	for _, id := range []Stage{StageReady, StageInProgress, StageInReview, StageShipped} {
		v, list := stage(id)
		col := workColumn{ID: "work-" + string(id), Title: v.Title, Count: len(list) + v.Omitted, Numbered: id == StageReady, Cards: faces(list, id != StageShipped), Omit: workOmitted(v.Omitted, id == StageShipped)}
		if col.Count == 0 {
			col.Empty = empty[id]
		}
		if id == StageShipped {
			col.Notes = unreleased
			// Done holds the cards the stage lists, then the ones it leaves
			// out, which the model still holds, newest first.
			var rest []Card
			for key, c := range cards {
				if v.Omitted > 0 && c.Stage == StageShipped && !slices.Contains(v.CardIDs, key) && !summary[key] && !messageOnlyCard(c) {
					rest = append(rest, c)
				}
			}
			slices.SortFunc(rest, func(a, b Card) int {
				if c := b.StageSince.Compare(a.StageSince); c != 0 {
					return c
				}
				return strings.Compare(a.ID, b.ID)
			})
			rest = rest[:min(len(rest), v.Omitted)]
			for _, c := range rest {
				mark(held, c)
			}
			p.Done, p.DoneCount, p.DoneNotes = append(col.Cards, faces(rest, false)...), col.Count, unreleased
			p.DoneOmit = workOmitted(v.Omitted-len(rest), true)
			p.DoneWords = "Shipped" + window + ", newest first."
			if col.Count == 0 {
				p.DoneWords = "No card was shipped" + window + "."
			}
			col.Omit = ""
			if floor, ok := workShippedFloor(m); ok {
				p.ShippedFloor = "Shows merged pull requests since " + pageTime(floor) + "; older ones are not read."
			}
			if len(list) > workShippedRows {
				col.Cards = col.Cards[:workShippedRows:workShippedRows]
			}
			if col.Count > len(col.Cards) {
				col.All = "All " + strconv.Itoa(col.Count) + " in Done"
			}
		} else {
			inWork += col.Count
		}
		p.Columns = append(p.Columns, col)
	}
	backlog, list := stage(StageBacklog)
	p.Backlog, p.BacklogOmit, p.BacklogCount = faces(list, false), workOmitted(backlog.Omitted, false), len(list)+backlog.Omitted
	blocked, list := stage(StageBlocked)
	p.BlockedOmit, p.BlockedCount = workOmitted(blocked.Omitted, false), len(list)+blocked.Omitted
	for i, w := range faces(list, true) {
		row := workBlocked{workCard: w}
		row.Label, row.Text, row.ForYou, row.Answer = workCause(list[i], byTask, inbox, now)
		p.Blocked = append(p.Blocked, row)
	}
	// Work without a card is each open request that an agent holds and no
	// card records, then each agent that runs and owns no card. The seat
	// rule is the one that Flow uses: an agent that is off holds no work.
	listed := map[string]bool{}
	seated := map[[2]string]bool{}
	for _, st := range m.Stations {
		owner := Owner{Kind: OwnerAgent, Session: st.Session, Handle: st.Handle}
		// A model that was read back from JSON holds no open work: its asks
		// do not say which card owns a request, so its requests are the
		// request cards of Flow alone.
		if m.openWork == nil || !liveMessageWorkOwner(m.Roster, owner, m.Config, now) {
			continue
		}
		for _, ask := range openWorkForSeat(m, st) {
			// The cards of a published model name a message by its public key.
			ask.Key, ask.obligationKey = m.PublicMessageKey(ask.Key), m.PublicMessageKey(ask.obligationKey)
			// A request that names a pull request in its subject, by its
			// address or as owner/repo#N, is the work of that card.
			var named Card
			for _, ref := range append(ForgeURLRefs(ask.Subject), forgeShortRefs(ask.Subject)...) {
				named.Related = append(named.Related, Token{Ref: ref})
			}
			listed[ask.obligationKey] = true
			if messageWorkRepresented(named, ask, cards, nil) {
				continue
			}
			seated[[2]string{st.Session, st.Handle}] = true
			p.NoCard = append(p.NoCard, workRequest(owner, seats, ask.Kind, ask.Subject, ask.Requester, ask.Opened, now))
		}
	}
	for _, c := range requests {
		fact := c.Items[0]
		if listed[fact.Ref.ID] {
			continue
		}
		asker := ""
		if r := fact.Requester; r != nil && r.Kind == OwnerHuman {
			asker = reservedHuman
		} else if r != nil {
			asker = r.Handle
		}
		seated[[2]string{fact.Owner.Session, fact.Owner.Handle}] = true
		// The since of a request is the time of its message: when it was asked.
		p.NoCard = append(p.NoCard, workRequest(fact.Owner, seats, messageWorkKind(fact), c.Title, asker, c.StageSince, now))
	}
	for _, st := range m.Stations {
		if st.State != StationWorking || len(st.Now) > 0 || seated[[2]string{st.Session, st.Handle}] {
			continue
		}
		var row workNoCard
		row.Agent, row.State, row.Dot, row.Stopped = workAgent(Owner{Kind: OwnerAgent, Session: st.Session, Handle: st.Handle}, seats[st.Handle])
		p.NoCard = append(p.NoCard, row)
	}
	agents := map[string]bool{}
	for _, row := range p.NoCard {
		agents[row.Agent] = true
	}
	var read bool
	p.Unread, read = workUnread(m, held)
	p.Lead, p.Rest = workLead(inWork, p.BlockedCount, waitYou, len(agents), len(known) > 0, read)
	p.NoCardFirst = inWork == 0
	tracker := ""
	for _, src := range m.Sources {
		if !workCardSource(src) {
			continue
		}
		if tracker == "" && src.Status == StatusOK && src.Name != "github" {
			tracker = sourceDisplayName(src.Name)
		}
		// The line above the lists already names a source it covers.
		if cause, _ := workUnreadCause(m, src); cause != "" {
			continue
		}
		if why := workSourceWords(src, known[src.Name], now); why != "" && inWork == 0 {
			p.Why = append(p.Why, why)
		}
	}
	if len(p.Why) > 0 && len(known) == 0 {
		p.Why = append([]string{"The board makes a card from a tracker task or a pull request."}, p.Why...)
	}
	if len(p.NoCard) > 0 {
		p.NoCardNote = "No task records this work, so it has no stage."
		if tracker != "" {
			p.NoCardNote += " A task for it in " + tracker + " puts it in a column."
		}
	}
	return p
}

// workCardSource reports a source that makes cards: a task tracker, a
// forge, or an external provider. The message sources make requests, and
// the board's own records make no card.
func workCardSource(src SourceView) bool {
	switch src.Name {
	case "beads", "github", "claude-tasks", "codex-goals":
		return true
	}
	return strings.HasPrefix(src.Name, "ext:")
}

// workSourceWords says why a source that the board read gives no card: it
// is off, not set up, or it was read and holds none. A source that the
// board holds a card from gets no words, and a source with a gap is named
// by the line that workUnreadCause makes.
func workSourceWords(src SourceView, fed bool, now time.Time) string {
	name := sourceDisplayName(src.Name)
	switch {
	case src.Status == StatusDisabled:
		return "No card comes from " + name + ": turned off in the board settings."
	case statusAbsentTool(src):
		return "No card comes from " + name + ": not set up."
	case fed:
		return ""
	case src.ObservedAt.IsZero():
		return "No card comes from " + name + "."
	}
	return "No card comes from " + name + ", read " + workAgo(now.Sub(src.ObservedAt)) + "."
}

// workShippedFloor is the time before which the forge read no merged pull
// request, when its read did not reach the whole Shipped window.
func workShippedFloor(m Model) (time.Time, bool) {
	for _, src := range m.Sources {
		if text, ok := strings.CutPrefix(src.Coverage.Window, forgeShippedWindow); ok && src.Name == "github" {
			if at, err := time.Parse(time.RFC3339, text); err == nil {
				return at, true
			}
		}
	}
	return time.Time{}, false
}

// workWindow is the Shipped window in words: " in the last 7 days".
func workWindow(d time.Duration) string {
	switch day := 24 * time.Hour; {
	case d <= 0:
		return ""
	case d == day:
		return " in the last day"
	case d%day == 0:
		return " in the last " + strconv.Itoa(int(d/day)) + " days"
	}
	return " in the last " + age(d)
}

// workOmitted says that a list leaves cards out; older is for a list that
// is newest first.
func workOmitted(n int, older bool) string {
	word := "more"
	if older {
		word = "older"
	}
	switch n {
	case 0:
		return ""
	case 1:
		return "1 " + word + " card is not on this page."
	}
	return strconv.Itoa(n) + " " + word + " cards are not on this page."
}

// workLead is the page's lead fact, from the counts alone. noCard is how
// many agents work without a card. read says the board read each card
// source in full: only then can the page say that no card is in work.
func workLead(inWork, blocked, waitYou, noCard int, anyCard, read bool) (lead, rest string) {
	switch {
	case inWork == 0 && !read:
		lead = "The board could not read every source."
	case !anyCard:
		lead = "No cards yet."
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
	switch {
	case noCard == 1:
		parts = append(parts, "1 agent has work that is not on a card.")
	case noCard > 1:
		parts = append(parts, strconv.Itoa(noCard)+" agents have work that is not on a card.")
	}
	return lead, strings.Join(parts, " ")
}

// workUnreadCause says in what way the board misses cards of a source, in
// the words Health has for it, or "" when it misses none. old says that
// the cards the board holds from the source may be from an earlier read.
// It is the one rule for a source with a gap: the line above the lists,
// the lead and the source sentences all follow it.
//
// A source that is off or not set up has no card to miss. A read that
// failed counts for every card source and for agent messages. A tracker,
// a forge and an external provider count with any other gap too, but a
// forge read whose only gap is the age floor of its merged and closed
// items misses no open card. A native task list holds what it read when
// a read skipped a record, so for it only a degraded read counts.
func workUnreadCause(m Model, src SourceView) (cause string, old bool) {
	if src.Status == StatusDisabled || statusAbsentTool(src) {
		return "", false
	}
	name := sourceDisplayName(src.Name)
	switch {
	case src.Name == "amq":
		if src.ReadFailed {
			return "could not read " + name, true
		}
	case !workCardSource(src):
	case src.ReadFailed || src.Status == StatusUnavailable || src.Status == StatusDegraded && src.Detail != "":
		return "could not read " + name, true
	case src.Name == "claude-tasks" || src.Name == "codex-goals":
		if src.Status == StatusDegraded {
			return "read part of " + name, false
		}
	default:
		stale := sourceStale(src, m.Config, m.GeneratedAt)
		gaps := src.Coverage.Truncated + src.Coverage.Skipped + src.Coverage.Unresolved
		switch {
		case stale && !src.Partial:
			return "has not read " + name + " recently", true
		case stale, src.Status == StatusDegraded, gaps > 0:
			return "read part of " + name, stale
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

// workCause says what a blocked card waits for, from the facts the model
// holds: the owner, a card that blocks it, or an agent. A card with none of
// these facts gets no words. The card that blocks it is the first open
// blocker the tracker names that the model holds a card for, with its stage
// and, when a source records it, its time in that stage; a blocker with no
// card is named by its reference. inbox holds the items the Inbox shows.
func workCause(c Card, byTask map[string]Card, inbox map[string]bool, now time.Time) (label, text string, forYou, answer bool) {
	if slices.Contains(c.Flags, FlagNeedsYou) {
		return "Waits for you.", "", true, inbox[c.ID]
	}
	var ids []string
	for _, it := range c.Items {
		for _, e := range it.Evidence {
			if e.Field == "open_blocker" && e.Value != "" && !slices.Contains(ids, e.Value) {
				ids = append(ids, e.Value)
			}
		}
	}
	more := ""
	switch len(ids) {
	case 0, 1:
	case 2:
		more = ", and 1 more card"
	default:
		more = ", and " + strconv.Itoa(len(ids)-1) + " more cards"
	}
	for _, id := range ids {
		b, ok := byTask[id]
		if !ok {
			continue
		}
		if text = strings.TrimSuffix(cleanTitle(clean(b.Title)), "."); text == "" {
			text = clean(id)
		}
		if slices.Contains(b.Flags, FlagNeedsYou) {
			return "Waits for you:", text + more + ".", true, inbox[b.ID]
		}
		// A card that is on no list, such as an epic with children, has
		// no stage to print.
		if b.Stage != "" {
			text += ", " + workStageWords(b.Stage)
			if !b.StageEntered.IsZero() {
				text += " for " + age(now.Sub(b.StageEntered))
			}
		}
		return "Waits for a card:", text + more + ".", false, false
	}
	if len(ids) > 0 {
		return "Waits for a card:", clean(strings.Join(ids, ", ")) + ".", false, false
	}
	var names []string
	for _, w := range c.WaitsOn {
		if w.Kind == OwnerAgent && w.Handle != "" && (len(c.Owners) == 0 || w.Handle != c.Owners[0].Handle) && !slices.Contains(names, clean(w.Handle)) {
			names = append(names, clean(w.Handle))
		}
	}
	if len(names) > 0 {
		return "Waits for an agent:", strings.Join(names, ", ") + ".", false, false
	}
	return "", "", false, false
}

func workStageWords(s Stage) string {
	if s == StageBacklog {
		return "in the backlog"
	}
	return strings.ToLower(s.Title())
}

// workRequest is the row of a request that no task records: who holds it,
// its subject, who asked and when.
func workRequest(owner Owner, seats map[string][]Station, kind, subject, asker string, opened, now time.Time) workNoCard {
	var row workNoCard
	row.Agent, row.State, row.Dot, row.Stopped = workAgent(owner, seats[owner.Handle])
	what := "a task"
	if kind == format.KindReviewRequest {
		what = "a review request"
	}
	row.Request = "“" + cleanTitle(clean(subject)) + "”, " + what
	switch asker {
	case "":
	case reservedHuman:
		row.Request += " from you"
	default:
		row.Request += " from " + clean(asker)
	}
	if !opened.IsZero() {
		row.Time = "asked " + workAgo(now.Sub(opened))
	}
	return row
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
