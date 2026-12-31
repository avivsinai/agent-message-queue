package board

import (
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// Stage is where a card's work is in its life. It is derived for each view
// from the published facts and never stored.
type Stage string

const (
	StageBacklog    Stage = "backlog"
	StageReady      Stage = "ready"
	StageInProgress Stage = "in_progress"
	StageInReview   Stage = "in_review"
	StageBlocked    Stage = "blocked"
	StageShipped    Stage = "shipped"
)

// Stages is the Flow display order.
var Stages = []Stage{StageBacklog, StageReady, StageInProgress, StageInReview, StageBlocked, StageShipped}

// Title is the stage heading.
func (s Stage) Title() string {
	switch s {
	case StageBacklog:
		return "Backlog"
	case StageReady:
		return "Ready"
	case StageInProgress:
		return "In progress"
	case StageInReview:
		return "In review"
	case StageBlocked:
		return "Blocked"
	case StageShipped:
		return "Shipped"
	}
	return ""
}

// Flag says who must act next. A flag is never a stage: a card in any stage
// can carry one.
type Flag string

const FlagNeedsYou Flag = "needs_you"

// CI is a pull request's checks rollup. It is shown on the card, never a
// stage.
type CI string

const (
	CIGreen   CI = "green"
	CIRed     CI = "red"
	CIRunning CI = "running"
	CINone    CI = "none"
)

// Text is the CI state in words.
func (c CI) Text() string {
	switch c {
	case CIGreen:
		return "CI green"
	case CIRed:
		return "CI red"
	case CIRunning:
		return "CI running"
	case CINone:
		return "no CI"
	}
	return ""
}

// StageView is one Flow column. CardIDs name cards of the model in display
// order; Omitted counts cards of the stage that are not listed.
type StageView struct {
	ID      Stage    `json:"id"`
	Title   string   `json:"title"`
	CardIDs []string `json:"card_ids"`
	Omitted int      `json:"omitted"`
}

// shippedShown is the most Shipped cards Flow lists; the rest stay in
// History.
const shippedShown = 12

// flowStage is the stage table, first match wins. fact is the card's
// authority fact; linked are the card's other members, however each joined
// (a relation, a Bead: body line, an external_ref). The stage reads ALL
// members of the group: an open pull request holds the card In review
// whatever the bead says (work that is not merged is not shipped); with no
// open PR and at least one merged PR the card is Shipped; otherwise the
// bead's own stage. It reports false when the card is not on Flow:
// finished work with no recorded close time inside the window and no open
// pull request. The time is the deciding fact's since; zero means unknown.
//
// entered says that the time is when the card entered the stage: a close, a
// review request, or the tracker's recorded start. Every other tracker time
// is the item's last edit, and a pull request's time is at best its
// creation, which can be long before it left draft or was sent for review.
// Those times order the stage and are not a time in it.
//
// A card that waits for the owner stays where the owner sees it: started
// work stays In progress, and work that is not started stands in Ready. It
// is never Backlog, which a face can fold away.
func flowStage(fact Item, linked []Item, shippedAfter time.Time) (stage Stage, since time.Time, entered, ok bool) {
	var messageReview *Item
	var shipped time.Time
	// waits says an open member waits for the owner; cardFlags reads the
	// same fact for the card's flag.
	waits := false
	members := append([]Item{fact}, linked...)
	for i := range members {
		it := &members[i]
		if evidenceValue(*it, "default_base_merge") == "false" {
			// This merge records stack evidence, not default-branch delivery.
			continue
		}
		if it.State == StateDone {
			if t := closeTime(*it); !t.IsZero() && !t.Before(shippedAfter) && t.After(shipped) {
				shipped = t
			}
			continue
		}
		waits = waits || needsHuman(*it)
		if messageWorkKind(*it) == format.KindReviewRequest && messageReview == nil {
			messageReview = it
		}
	}
	pull, _ := stagePull(members)
	started := evidenceAt(fact, "started_at")
	switch {
	case pull != nil && !isDraft(*pull):
		return StageInReview, pull.Reason.Since, false, true
	case pull != nil:
		return StageInProgress, pull.Reason.Since, false, true
	case !shipped.IsZero():
		return StageShipped, shipped, true, true
	case messageReview != nil:
		return StageInReview, messageReview.Reason.Since, true, true
	case fact.State == StateBlocked:
		return StageBlocked, fact.Reason.Since, false, true
	case fact.State == StateNeedsHuman && evidenceValue(fact, "status") == "in_progress":
		return StageInProgress, fact.Reason.Since, false, true
	case fact.State == StateActive && ForgeType(fact) != ForgePullRequest:
		return StageInProgress, fact.Reason.Since, !started.IsZero() && started.Equal(fact.Reason.Since), true
	case fact.State == StateDone:
		return "", time.Time{}, false, false
	case fact.State == StateQueued, waits:
		return StageReady, fact.Reason.Since, false, true
	}
	return StageBacklog, fact.Reason.Since, false, true
}

// stageEntered is a card's entry time: since when it is one, else zero.
func stageEntered(since time.Time, entered bool) time.Time {
	if entered {
		return since
	}
	return time.Time{}
}

// stagePull is the open pull request that decides a card's stage, and how
// many other open pull requests the members hold. A pull request that is
// not a draft decides before a draft; among equals the first member does.
// members are the card's deciding fact and then its other members in
// reference order.
func stagePull(members []Item) (pull *Item, others int) {
	open := 0
	seen := map[Ref]bool{}
	for i := range members {
		it := &members[i]
		if it.State == StateDone || ForgeType(*it) != ForgePullRequest || evidenceValue(*it, "default_base_merge") == "false" || seen[it.Ref] {
			continue
		}
		seen[it.Ref] = true
		open++
		if pull == nil || isDraft(*pull) && !isDraft(*it) {
			pull = it
		}
	}
	return pull, max(open-1, 0)
}

// cardMembers are a placed card's items in the order the stage table reads
// them: the deciding fact, then the other members in reference order.
func cardMembers(c Card) []Item {
	if len(c.Items) == 0 {
		return nil
	}
	members := slices.Clone(c.Items)
	sort.SliceStable(members[1:], func(i, j int) bool { return members[1+i].Ref.ID < members[1+j].Ref.ID })
	return members
}

// itemsHave reports whether items already holds ref; refsHave the same for
// a ref slice. A member can reach a card twice (a relation on the fact and
// its own claim); the card lists it once.
func itemsHave(items []Item, ref Ref) bool {
	for _, it := range items {
		if it.Ref == ref {
			return true
		}
	}
	return false
}

func refsHave(refs []Ref, ref Ref) bool {
	for _, r := range refs {
		if r == ref {
			return true
		}
	}
	return false
}

// openedAt is when the pull request that decides the stage of members was
// created, or zero when no pull request is open or its creation time was
// not read. It is the open age of the pull request that the card names, not
// a time in the stage: a reviewer can be asked long after it opened.
func openedAt(members []Item) time.Time {
	pull, _ := stagePull(members)
	if pull == nil {
		return time.Time{}
	}
	for _, e := range pull.Evidence {
		if e.Field == "createdAt" && !e.At.IsZero() {
			return e.At
		}
	}
	return time.Time{}
}

// askedAt is when an agent was sent the todo that a message-only card
// stands for, or zero for any other card. The message records it.
func askedAt(c Card) time.Time {
	if len(c.Items) == 0 || !messageOnlyCard(c) || messageWorkKind(c.Items[0]) != format.KindTodo {
		return time.Time{}
	}
	return c.Items[0].Reason.Since
}

// closeTime is when finished work finished, or zero when no source records
// it. A bead's close time is its closed_at; a fact read before that field
// was kept has since = updated_at, which bd sets when it closes the bead.
// A forge item is done since it merged or closed. A Codex or Claude task
// records no close time.
func closeTime(it Item) time.Time {
	if it.State != StateDone {
		return time.Time{}
	}
	for _, e := range it.Evidence {
		if e.Field == "closed_at" && !e.At.IsZero() {
			return e.At
		}
	}
	if it.Ref.Kind == RefBead || it.Ref.Kind == RefForge {
		return it.Reason.Since
	}
	return time.Time{}
}

func isDraft(it Item) bool {
	for _, e := range it.Evidence {
		if e.Field == "isDraft" && e.Value == "true" {
			return true
		}
	}
	return false
}

func evidenceValue(it Item, field string) string {
	for _, e := range it.Evidence {
		if e.Field == field {
			return e.Value
		}
	}
	return ""
}

// evidenceAt returns a recorded fact's time; zero when the card does not
// carry the field.
func evidenceAt(it Item, field string) time.Time {
	for _, e := range it.Evidence {
		if e.Field == field {
			return e.At
		}
	}
	return time.Time{}
}

// ciOf reads a pull request's checks rollup.
// cardFacts names each forge member of a one-card group in Link order:
// a merged pull request is
// "PR #1664 ● CI green", an open one carries its review or check words,
// an issue is "Issue #1660". The tracker item is the card itself and
// speaks in the title, so it never gets a fact line.
func cardFacts(items []Item, now time.Time) []string {
	facts := []string{}
	for _, it := range items {
		if it.Ref.Kind != RefForge {
			continue
		}
		switch ForgeType(it) {
		case ForgePullRequest:
			facts = append(facts, factLine(it, "PR", now))
		case ForgeIssue:
			facts = append(facts, factLine(it, "Issue", now))
		}
	}
	return facts
}

// factLine renders one forge member: the kind word, the number, and the
// state words the item already carries. An open issue carries its age by
// the one duration helper; a pull request's age is the card's own line.
func factLine(it Item, kind string, now time.Time) string {
	_, n, ok := strings.Cut(it.Ref.ID, "#")
	if !ok {
		return kind
	}
	line := kind + " #" + n
	if kind == "Issue" && it.State != StateDone {
		if created := evidenceAt(it, "createdAt"); !created.IsZero() {
			line += " · open " + age(now.Sub(created))
		}
	}
	for _, word := range forgeStateWords(it) {
		line += " ● " + word
	}
	return line
}

// forgeStateWords are the review and check words a forge item carries, in
// the one wording every face prints.
func forgeStateWords(it Item) []string {
	var words []string
	switch {
	case it.State == StateDone:
		words = append(words, "merged")
	case evidenceValue(it, "reviewDecision") == "APPROVED":
		words = append(words, "approved")
	case evidenceValue(it, "reviewDecision") == "CHANGES_REQUESTED":
		words = append(words, "changes requested")
	case evidenceValue(it, "reviewDecision") == "REVIEW_REQUIRED":
		words = append(words, "review requested")
	}
	switch evidenceValue(it, "checks") {
	case "SUCCESS":
		words = append(words, "CI green")
	case "FAILURE", "ERROR":
		words = append(words, "CI red")
	case "PENDING", "EXPECTED":
		words = append(words, "CI running")
	}
	return words
}

func ciOf(pr Item) CI {
	switch evidenceValue(pr, "checks") {
	case "SUCCESS":
		return CIGreen
	case "FAILURE", "ERROR":
		return CIRed
	case "PENDING", "EXPECTED":
		return CIRunning
	}
	return CINone
}

// publishedForgeLinks applies the same-work resolver to stored task facts and
// forge observations, which the snapshot reads separately. A group spanning
// distinct task cards cannot supply an unambiguous owner for a forge item.
func publishedForgeLinks(m *Model, forge []Item) map[string][]Item {
	if len(forge) == 0 {
		return nil
	}
	items := slices.Clone(forge)
	taskIDs := map[taskRef]string{}
	for _, c := range m.FlowCards() {
		if !c.current {
			continue
		}
		for _, it := range c.Items {
			if it.Ref.Kind == RefForge {
				continue
			}
			key := taskRef{it.Namespace, it.Ref}
			if id, exists := taskIDs[key]; exists && id != c.ID {
				taskIDs[key] = ""
			} else {
				taskIDs[key] = c.ID
			}
			items = append(items, it)
		}
	}
	linked := map[string][]Item{}
	for _, g := range Link(items) {
		var task string
		var members []Item
		for _, it := range g.items {
			if it.Ref.Kind == RefForge {
				members = append(members, it)
				continue
			}
			id := taskIDs[taskRef{it.Namespace, it.Ref}]
			if id == "" || (task != "" && id != task) {
				task = ""
				break
			}
			task = id
		}
		if task != "" && len(members) != 0 {
			linked[task] = append(linked[task], members...)
		}
	}
	return linked
}

// messageWorkKind identifies the two agent obligations that are work. Other
// obligations stay requests, and a retained requested fact never becomes work
// merely because its opener has one of these kinds.
func messageWorkKind(it Item) string {
	if it.State != StateActive || it.Ref.Kind != RefObligation || it.Obligation == nil {
		return ""
	}
	kind := evidenceValue(it, "kind")
	if kind == format.KindTodo || kind == format.KindReviewRequest {
		return kind
	}
	return ""
}

func messageOnlyCard(c Card) bool {
	for _, it := range c.Items {
		if it.Ref.Kind != RefObligation {
			return false
		}
	}
	return len(c.Items) != 0
}

// liveMessageWorkOwner uses the same Off evidence as the Floor. A quiet
// seat can still hold work; a missing roster seat or an Off seat cannot put a
// message-only card into an active column.
func liveMessageWorkOwner(roster []RosterSession, owner Owner, cfg Config, now time.Time) bool {
	for _, session := range roster {
		for _, agents := range [][]RosterAgent{session.Agents, session.Quiet} {
			for _, agent := range agents {
				if agent.Session != owner.Session || agent.Handle != owner.Handle {
					continue
				}
				if agent.Doorbell != nil && agent.Doorbell.ProcessGone && !processGoneRebutted(agent) {
					return false
				}
				return !ordinarySeatOff(agent, cfg, now)
			}
		}
	}
	return false
}

// messageWorkRepresented reports whether an existing non-message card already
// owns the opener. Dispatch tokens can live on either card; related PR refs
// stay on the message and are compared with separate forge observations.
// Neither comparison turns a prose mention into a same-work card merge.
func messageWorkRepresented(c Card, ask openWorkAsk, cards map[string]Card, forge []Item) bool {
	names := func(ref Ref) bool {
		for _, token := range c.Related {
			if token.Ref == ref {
				return true
			}
		}
		for _, it := range c.Items {
			for _, relation := range it.Relations {
				if relation.To == ref {
					return true
				}
			}
		}
		return false
	}
	messageRef, hasMessageRef := AMQMessage(ask.Key)
	for id, other := range cards {
		if id == c.ID || !other.current || messageOnlyCard(other) {
			continue
		}
		for _, attachment := range other.Attachments {
			if ask.Key != "" && attachment.Message.Key == ask.Key {
				return true
			}
		}
		for _, ref := range cardTaskRefs(other) {
			if (ask.taskRef != "" && ask.taskRef == ref) || (ask.BeadID != "" && ask.BeadID == ref) ||
				(ask.Thread != "" && ask.Thread == format.DispatchThreadID(ref)) {
				return true
			}
		}
		if hasMessageRef {
			for _, token := range other.Related {
				if token.Ref == messageRef {
					return true
				}
			}
		}
		for _, it := range other.Items {
			if it.Ref.Kind != RefObligation && names(it.Ref) {
				return true
			}
		}
	}
	for _, it := range forge {
		if names(it.Ref) {
			return true
		}
	}
	return false
}

// buildFlow places every current card, and every forge item no current task
// claims as the same work, into one stage. A forge item rides on a task card
// through an explicit same_work relation in either direction; a pull request that only
// names a bead stays its own card. forge holds the published forge items;
// in supplies the clock, window, bead vocabulary, and observation times.
func buildFlow(m *Model, forge []Item, in Input, observed map[string]time.Time) {
	shippedAfter := in.Now.Add(-in.Config.ShippedWindow)
	published := publishedForgeLinks(m, forge)
	claimed := map[Ref]bool{}
	byStage := map[Stage][]*Card{}
	cards := m.FlowCards()
	openByObligation := map[string]openWorkAsk{}
	for _, ask := range m.openWork {
		openByObligation[ask.obligationKey] = ask
	}
	messageAdmitted := func(it Item) bool {
		_, open := openByObligation[it.Ref.ID]
		return (m.openWork == nil || open) && liveMessageWorkOwner(m.Roster, it.Owner, m.Config, m.GeneratedAt)
	}
	place := func(c *Card) {
		if !c.current || len(c.Items) == 0 {
			return
		}
		fact := c.Items[0]
		if messageWorkKind(fact) != "" && messageOnlyCard(*c) {
			if !messageAdmitted(fact) || messageWorkRepresented(*c, openByObligation[fact.Ref.ID], cards, forge) {
				return
			}
		}
		// An epic that has children is not a card on Flow (RATIFIED: epics are
		// not cards); its children carry "Part of". An epic with no children is
		// a card like any task.
		if isEpicCard(*c) && epicHasChildren(m, c.Items[0].Ref) {
			return
		}
		linked := published[c.ID]
		seen := map[Ref]bool{}
		for _, it := range linked {
			seen[it.Ref] = true
		}
		// A closed, expired, or off-seat obligation must not move an existing
		// card. If it was the stored authority, stage the non-message member.
		if messageWorkKind(fact) != "" && !messageAdmitted(fact) {
			for _, it := range c.Items[1:] {
				if it.Ref.Kind != RefObligation {
					fact = it
					break
				}
			}
		}
		// Every card item beyond the authority fact is a member however it
		// joined (a relation on the fact, a Bead: body line of its own).
		// The same member can appear twice when both hold; dedup by ref.
		for _, it := range c.Items[1:] {
			if messageWorkKind(it) != "" && !messageAdmitted(it) {
				continue
			}
			if !seen[it.Ref] {
				seen[it.Ref] = true
				linked = append(linked, it)
			}
		}
		sort.Slice(linked, func(i, j int) bool { return linked[i].Ref.ID < linked[j].Ref.ID })
		stage, since, entered, ok := flowStage(fact, linked, shippedAfter)
		if !ok {
			return
		}
		for _, f := range linked {
			claimed[f.Ref] = true
			if f.Ref != fact.Ref && !itemsHave(c.Items, f.Ref) {
				c.Items = append(c.Items, f)
			}
			if !refsHave(c.Refs, f.Ref) {
				c.Refs = append(c.Refs, f.Ref)
			}
			if ForgeType(f) == ForgePullRequest {
				if a, ok := OpenPR(f.Ref); ok {
					c.Actions = append(c.Actions, a)
				}
			}
		}
		// A joined card's owner is the tracker owner; a PR author's identity
		// names the push, it does not own the work.
		if len(c.Owners) > 1 {
			c.Owners = []Owner{c.Owners[0]}
			marks := c.Marks[:0]
			for _, mk := range c.Marks {
				if mk != "owners disagree" {
					marks = append(marks, mk)
				}
			}
			c.Marks = marks
		}
		c.Facts = cardFacts(c.Items[1:], in.Now)
		if line := contestedWords(*c); line != "" {
			c.Facts = append(c.Facts, line)
		}
		noteUnresolvedTrailer(c, in)
		c.Stage, c.StageSince, c.StageEntered = stage, since, stageEntered(since, entered)
		c.OpenedAt = openedAt(cardMembers(*c))
		if c.Summary == "" {
			c.Summary = cardSummary(c.Items)
		}
		for _, f := range linked {
			if f.State == StateDone || ForgeType(f) != ForgePullRequest {
				continue
			}
			if c.CI == "" {
				c.CI = ciOf(f)
			}
			if evidenceValue(f, "reviewDecision") == "CHANGES_REQUESTED" {
				c.Marks = append(c.Marks, "changes requested")
			}
			if evidenceValue(f, "mergeable") == "CONFLICTING" {
				c.Marks = append(c.Marks, "conflicting")
			}
		}
		if stage == StageInReview {
			switch fact.State {
			case StateDone:
				c.Marks = append(c.Marks, "tracker done; PR still open")
			case StateBlocked:
				c.Marks = append(c.Marks, fact.Reason.Text)
			}
		}
		c.Flags = cardFlags(*c)
		byStage[stage] = append(byStage[stage], c)
	}
	for i := range m.Columns {
		for j := range m.Columns[i].Cards {
			place(&m.Columns[i].Cards[j])
		}
	}
	for i := range m.Historical {
		place(&m.Historical[i])
	}

	m.Forge = []Card{}
	for _, it := range forge {
		if claimed[it.Ref] {
			continue
		}
		items := ResolveMentions([]Item{it}, in.Known)
		stage, since, entered, ok := flowStage(items[0], items, shippedAfter)
		if !ok {
			continue
		}
		col, idx := Place(items)
		if idx < 0 {
			idx = 0
		}
		c := buildCard(group{items: items}, col, idx, in, observed, nil, nil, nil)
		c.Stage, c.StageSince, c.StageEntered, c.current = stage, since, stageEntered(since, entered), true
		c.OpenedAt = openedAt(cardMembers(c))
		if ForgeType(it) == ForgePullRequest && it.State != StateDone {
			c.CI = ciOf(it)
		}
		c.Flags = cardFlags(c)
		if line := contestedWords(c); line != "" {
			c.Facts = append(c.Facts, line)
		}
		noteUnresolvedTrailer(&c, in)
		m.Forge = append(m.Forge, c)
	}
	attachEpics(m)
	sort.Slice(m.Forge, func(i, j int) bool { return m.Forge[i].ID < m.Forge[j].ID })
	for i := range m.Forge {
		byStage[m.Forge[i].Stage] = append(byStage[m.Forge[i].Stage], &m.Forge[i])
	}

	m.Flow = []StageView{}
	for _, stage := range Stages {
		cards := byStage[stage]
		sortFlow(stage, cards)
		v := StageView{ID: stage, Title: stage.Title(), CardIDs: []string{}}
		for i, c := range cards {
			if stage == StageShipped && i == shippedShown {
				v.Omitted = len(cards) - i
				break
			}
			v.CardIDs = append(v.CardIDs, c.ID)
		}
		m.Flow = append(m.Flow, v)
	}
	placeOwnerPulls(m)
}

// ownerPull is the open pull request that makes a task's card wait for the
// owner, when no other open item of the card does.
func ownerPull(c Card) *Item {
	var pull *Item
	for i := range c.Items {
		it := &c.Items[i]
		switch {
		case it.State == StateDone || !needsHuman(*it):
		case i == 0 || ForgeType(*it) != ForgePullRequest:
			return nil
		case pull == nil:
			pull = it
		}
	}
	return pull
}

// placeOwnerPulls moves a task whose linked pull request asks for the owner
// to the owner's column, with the pull request's reason. The tracker's fact
// alone chose the column, and the flag reads every item of the card.
func placeOwnerPulls(m *Model) {
	var asked []Card
	for i := range m.Columns {
		if m.Columns[i].ID == ColumnWaiting {
			continue
		}
		m.Columns[i].Cards = slices.DeleteFunc(m.Columns[i].Cards, func(c Card) bool {
			pull := ownerPull(c)
			if pull == nil || !slices.Contains(c.Flags, FlagNeedsYou) {
				return false
			}
			c.Column, c.Reason, c.ReasonSource, c.WaitsOn = ColumnWaiting, pull.Reason, pull.Source, pull.WaitsOn
			asked = append(asked, c)
			return true
		})
	}
	for i := range m.Columns {
		if m.Columns[i].ID == ColumnWaiting && len(asked) > 0 {
			m.Columns[i].Cards = append(m.Columns[i].Cards, asked...)
			sortCards(ColumnWaiting, m.Columns[i].Cards)
		}
	}
}

// noteUnresolvedTrailer annotates only a PR that stayed on its own card.
func noteUnresolvedTrailer(c *Card, in Input) {
	if len(c.Items) != 1 || ForgeType(c.Items[0]) != ForgePullRequest {
		return
	}
	if line := unresolvedTrailerWords(c.Items[0], in); line != "" {
		c.Facts = append(c.Facts, line)
	}
}

// unresolvedTrailerWords names an unresolved same-work claim without joining
// it. Only a complete beads read proves that the named bead does not exist.
func unresolvedTrailerWords(it Item, in Input) string {
	var ref Ref
	for _, relation := range it.Relations {
		if relation.Kind == RelationSameWork && relation.Basis == "pr_trailer" && relation.To.Kind == RefBead {
			ref = relation.To
			break
		}
	}
	if ref.ID == "" {
		return ""
	}
	// Do not consult in.Known here: CommitState retains statuses across
	// acquisitions, so a bead removed by the latest complete read can remain
	// known. Current BeadIDs distinguishes an existing but contested bead
	// (which correctly stays on its own PR card) from positive absence.
	complete := false
	for _, nr := range in.Results {
		if nr.Name != "beads" {
			continue
		}
		if nr.Result.BeadIDs[ref.ID] != "" {
			return ""
		}
		if beadsComplete(nr.Result) {
			complete = true
		}
	}
	if !complete {
		return "Bead: " + ref.ID + " is unverified; tracker coverage is incomplete."
	}
	return "Bead: " + ref.ID + " is not in the tracker; edit the PR trailer to name an existing bead."
}

// contestedWords is the one contested-claim line for every face: a same-work
// target a second bead claims joins neither, and the claiming card says so.
func contestedWords(c Card) string {
	if len(c.Contested) < 2 {
		return ""
	}
	ids := make([]string, 0, len(c.Contested))
	for _, r := range c.Contested {
		ids = append(ids, r.ID)
	}
	return "Names two tasks: " + strings.Join(ids, ", ") + "; joined to neither."
}

// partOfWords is the one epic line for every face: the child card says
// "Part of: <title> (<d> of <t> done)"; empty when the card is no child.
func partOfWords(c Card) string {
	if c.Epic == nil {
		return ""
	}
	return "Part of: " + c.Epic.Title + " (" + strconv.Itoa(c.Epic.Done) + " of " + strconv.Itoa(c.Epic.Of) + " done)"
}

// attachEpics names each card's parent epic: an epic is not a card, so a
// child
// says "Part of: <title> (<d> of <t> done)". The counts come from the
// snapshot's bead items: Of counts the parent's child beads, Done the
// closed ones; a child outside the snapshot is simply not counted.
func attachEpics(m *Model) {
	// One pass over every card's bead items: each parent epic's title,
	// child count, and done count; then each child card names its epic.
	// The counts come from the snapshot's cards: Of counts the epic's
	// child beads in the snapshot, Done the closed ones; a child outside
	// the snapshot is not counted.
	type epic struct {
		done int
		of   int
	}
	epics := map[Ref]*epic{}
	titles := map[Ref]string{}
	visit := func(cards []Card, count bool) {
		for i := range cards {
			if cards[i].Historical && !cards[i].current {
				continue
			}
			for _, it := range cards[i].Items {
				if it.Ref.Kind == RefBead && titles[it.Ref] == "" {
					titles[it.Ref] = it.Title
				}
				if !count || it.Ref.Kind != RefBead {
					continue
				}
				for _, r := range it.Relations {
					if r.Kind != RelationRelated || r.Basis != "parent-child" {
						continue
					}
					e := epics[r.To]
					if e == nil {
						e = &epic{}
						epics[r.To] = e
					}
					e.of++
					if it.State == StateDone {
						e.done++
					}
				}
			}
		}
	}
	visit(m.Historical, true)
	for i := range m.Columns {
		visit(m.Columns[i].Cards, true)
	}
	visit(m.Forge, true)
	if len(epics) == 0 {
		return
	}
	attach := func(cards []Card) {
		for i := range cards {
			c := &cards[i]
			for _, it := range c.Items {
				if it.Ref.Kind != RefBead {
					continue
				}
				for _, r := range it.Relations {
					if r.Kind != RelationRelated || r.Basis != "parent-child" {
						continue
					}
					if e := epics[r.To]; e != nil && c.Epic == nil {
						title := titles[r.To]
						if title == "" {
							title = r.To.ID
						}
						c.Epic = &EpicRef{ID: r.To.ID, Title: title, Done: e.done, Of: e.of}
					}
				}
			}
		}
	}
	for i := range m.Columns {
		attach(m.Columns[i].Cards)
	}
	attach(m.Historical)
	attach(m.Forge)
}

// isEpicCard says whether the card's authority bead is an epic issue.
func isEpicCard(c Card) bool {
	return isEpic(c)
}

// epicHasChildren says whether any card's bead names ref as its parent.
func epicHasChildren(m *Model, epic Ref) bool {
	for i := range m.Columns {
		for _, c := range m.Columns[i].Cards {
			for _, it := range c.Items {
				if it.Ref.Kind != RefBead {
					continue
				}
				for _, r := range it.Relations {
					if r.Kind == RelationRelated && r.Basis == "parent-child" && r.To == epic {
						return true
					}
				}
			}
		}
	}
	return false
}

// cardFlags says who must act next: Needs you when an open item of the card
// waits on the human (the predicate of the Needs you column).
func cardFlags(c Card) []Flag {
	for _, it := range c.Items {
		if it.State != StateDone && needsHuman(it) {
			return []Flag{FlagNeedsYou}
		}
	}
	return nil
}

// sortFlow orders one stage. Shipped is newest first, so its listed cards
// are the most recent work. Elsewhere flagged cards come first; then Ready
// and Backlog by recorded priority; then oldest in stage first, with an
// unknown age last.
func sortFlow(stage Stage, cards []*Card) {
	sort.SliceStable(cards, func(i, j int) bool {
		a, b := cards[i], cards[j]
		as, bs := a.StageSince, b.StageSince
		if stage == StageShipped && !as.Equal(bs) {
			return as.After(bs)
		}
		if fa, fb := len(a.Flags) > 0, len(b.Flags) > 0; fa != fb {
			return fa
		}
		if stage == StageReady || stage == StageBacklog {
			pa, ka := recordedPriority(*a)
			pb, kb := recordedPriority(*b)
			if ka != kb {
				return ka
			}
			if pa != pb {
				return pa < pb
			}
		}
		if as.IsZero() != bs.IsZero() {
			return !as.IsZero()
		}
		if !as.Equal(bs) {
			return as.Before(bs)
		}
		return a.ID < b.ID
	})
}

// FlowCards indexes every card a Flow stage can name.
func (m Model) FlowCards() map[string]Card {
	out := map[string]Card{}
	for _, c := range m.Historical {
		out[c.ID] = c
	}
	for _, col := range m.Columns {
		for _, c := range col.Cards {
			out[c.ID] = c
		}
	}
	for _, c := range m.Forge {
		out[c.ID] = c
	}
	return out
}

// flowSummary is what a Flow card shows on every face.
type flowSummary struct {
	Owner, PR, CI, Age, Names string
	NeedsYou                  bool
	Door                      string
}

func summarizeFlow(c Card, now time.Time) flowSummary {
	s := flowSummary{Owner: "no owner yet", CI: c.CI.Text()}
	if len(c.Owners) > 0 {
		var names []string
		for _, o := range c.Owners {
			names = append(names, personWords(o))
		}
		s.Owner = strings.Join(names, ", ")
	}
	if cardDoor(c) == DoorOneWay {
		s.Door = DoorOneWay
	}
	// Age is the time in the stage. A card with no recorded entry time has
	// none: its StageSince can be the last edit of the task.
	if !c.StageEntered.IsZero() {
		s.Age = age(now.Sub(c.StageEntered))
	}
	for _, it := range c.Items {
		if it.Ref.Kind == RefForge && it.State != StateDone && ForgeType(it) == ForgePullRequest {
			if _, n, ok := strings.Cut(it.Ref.ID, "#"); ok {
				s.PR = "#" + n
			}
			break
		}
	}
	if c.Authority == "" {
		var beads []string
		for _, t := range c.Related {
			if t.Ref.Kind == RefBead && t.Inferred {
				beads = append(beads, t.Ref.ID)
			}
		}
		if len(beads) > 0 {
			s.Names = "names bead " + strings.Join(beads, ", ")
		}
	}
	for _, f := range c.Flags {
		s.NeedsYou = s.NeedsYou || f == FlagNeedsYou
	}
	return s
}

// flowLegend is the lifecycle in the reader's words.
const flowLegend = "Backlog → Ready → In progress → In review → Shipped. Blocked can happen at any point."
