package board

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/ownerask"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/picture"
	"github.com/avivsinai/agent-message-queue/internal/reviewaudit"
)

// pageInbox is the Inbox view. The default shows the first viewLimit owner
// items; every item stays in the document so a type filter can show all its
// matches. More counts the rows hidden only from that default.
type pageInbox struct {
	// Lead is the lead fact of the page, and Rest the sentence after it.
	Lead, Rest string
	// Now is the now-line: one link for each other page of this render whose
	// figure is known. writePage takes each figure from that page.
	Now           []pageNowLink
	More          string
	MoreCount     int
	GateWarning   string
	DialogWarning string
	Count         int
	Items         []inboxTemplateItem
	Older         *pageOlderObligations
	// Answered are the newest answers, and AnsweredMore the rest of the
	// window, which sit in one closed disclosure.
	Answered      []pageAnswered
	AnsweredMore  []pageAnswered
	Decided       []pageDecided
	DecidedWindow string
	DecidedMore   []pageDecided
	AwayUntil     string
	AwayID        string
	AwayUntilAt   string
	DecidedAway   []pageDecided
	// Messages are the plain messages to the owner, on their own tab: one
	// row for each subject of each agent. MessageCount is every unread
	// message, the ones with no row too. MessagesRead is the one command,
	// copied and never shown, that reads them in a terminal.
	Messages        []pageMessageGroup
	MessageCount    int
	Follows         []pageOwnerFollow
	FollowReadError string
	WriteToken      string
	// Dismissed are the messages that the owner dismissed, in the same rows.
	// DismissedCount is all of them and DismissedMore the ones not shown.
	Dismissed      []pageMessageGroup
	DismissedCount int
	DismissedMore  int
	MessagesRead   string
	// MessagesNote is the read line's sentence. It also counts the unread
	// mail with no row, so every unread message has a sign.
	MessagesNote string
	// ShowFilters says that Waiting is long enough, or has teams enough, for
	// the kind chips and the team select.
	ShowFilters    bool
	Filters        []pageInboxFilter
	TeamFilters    []pageInboxTeamFilter
	BetweenOpen    int
	BetweenReplied int
	BetweenUnknown int
	BetweenClosed  int
	OpenBetween    []InboxBetweenRow
	RepliedBetween []InboxBetweenRow
	ClosedBetween  []InboxBetweenRow
	UnknownBetween []InboxBetweenRow
	HasTeams       bool
	// Elsewhere is the quiet "Opened elsewhere" group when follow_own_items_in
	// is enabled for this project. It never counts as waiting on the owner.
	Elsewhere *pageElsewhere
}

type pageElsewhere struct {
	ReadError string
	CutNotes  []string
	Items     []pageElsewhereItem
	Empty     string
}

type pageElsewhereItem struct {
	Title      string
	Repo       string
	Number     int
	Private    bool
	Event      string
	EventAt    string
	EventTime  string
	URL        string
	HistoryCut bool
}

type pageInboxFilter struct {
	Kind, Label string
	Count       int
}

// pageNowLink is one link of the now-line: a figure of another page, in the
// words of that page, and the route that shows it.
type pageNowLink struct {
	Route, Text string
}

type pageInboxTeamFilter struct {
	Session, Label string
	Count          int
}

type inboxTemplateItem struct {
	pageInboxItem
	WriteToken  string
	BeyondLimit bool
	// Open marks the one item the page shows open: the first. The others
	// are rows that open on a press.
	Open bool
}

// pageInboxGroup is one list of Waiting: the items that block work, then the
// items that can wait. Count is every item of the group, shown or not.
type pageInboxGroup struct {
	Key, Label string
	Blocking   bool
	Count      int
	Items      []inboxTemplateItem
}

// Groups splits the items into the two lists of Waiting and keeps their
// order. A group with no item has no list.
func (p pageInbox) Groups() []pageInboxGroup {
	groups := []pageInboxGroup{{Key: "blocks", Label: "Blocks work", Blocking: true}, {Key: "wait", Label: "Can wait"}}
	for _, item := range p.Items {
		g := &groups[1]
		if item.Blocking {
			g = &groups[0]
		}
		g.Items = append(g.Items, item)
		g.Count++
	}
	return slices.DeleteFunc(groups, func(g pageInboxGroup) bool { return g.Count == 0 })
}

// AnsweredCount is every answer of the window, the ones behind "Show more" too.
func (p pageInbox) AnsweredCount() int { return len(p.Answered) + len(p.AnsweredMore) }

// DecidedCount is every row of "Decided without you".
func (p pageInbox) DecidedCount() int { return len(p.Decided) + len(p.DecidedMore) }

type pageOlderObligations struct {
	Window       string
	Total        int
	Owner        []inboxTemplateItem
	Live         int
	OffOrDormant int
	Unknown      int
	Agents       []OlderAgent
}

func newInboxTemplateItem(it OwnerItem, now time.Time) inboxTemplateItem {
	item := buildInboxItem(it, now)
	item.FilterKind = ownerItemFilterKind(it)
	// The base root is AMQ bookkeeping, not a team: its cards carry no team.
	item.FilterTeam = inboxTeamKey(it.teamSession)
	return inboxTemplateItem{pageInboxItem: item}
}

// prepareInboxTemplateItems binds the page's write token to its cards and
// decided rows: only a page that can write gets answer and overrule controls.
func prepareInboxTemplateItems(p *pageInbox, writeToken string) {
	for i := range p.Items {
		p.Items[i].WriteToken = writeToken
	}
	if p.Older != nil {
		for i := range p.Older.Owner {
			p.Older.Owner[i].WriteToken = writeToken
		}
	}
	for _, rows := range [][]pageDecided{p.Decided, p.DecidedMore, p.DecidedAway} {
		for i := range rows {
			rows[i].WriteToken = writeToken
		}
	}
	for _, rows := range [][]pageMessageGroup{p.Messages, p.Dismissed} {
		for i := range rows {
			rows[i].WriteToken = writeToken
		}
	}
}

// pageAnswered is one closed-history row: the chosen words, when, and the
// exact drained-receipt evidence when it exists.
type pageAnswered struct {
	ID, Title, Answer, From string
	AnsweredAt, AnsweredAge string
	ReadStatus              string
	ReadAt, ReadAge         string
	Read                    *Action
	SettledInChat           bool
	Body, BodyLede          string
	BodyCut, BodyLong       bool
	Options                 []pageAnsweredOption
	AnswerNote              string
	// Thread is the question's thread, which the row draws when it opens.
	Thread      []pageOwnerThreadMessage
	ThreadOlder int
}

type pageAnsweredOption struct {
	Label  string
	Chosen bool
}

// answeredViewLimit is how many answers the Answered list shows open.
const answeredViewLimit = 5

// pageDecided is one row of "Decided without you": what an agent chose, what
// it did not, how to undo it, and one overrule command per option not taken.
type pageDecided struct {
	ID, Title, Summary, From string
	Chose, NotChosen         string
	Age, AgeAt               string
	Undo, TaskRef            string
	Options                  []string
	Replied, RepliedAge      string
	NoOverrule               string
	// Until is when the overrule window of the row closes.
	Until, UntilAt string
	Buttons        []pageButton
	Commands       []Action
	CheckThread    string
	// OverruleKey is the record key the live page posts. It carries no
	// route: the served action resolves the record again.
	OverruleKey string
	WriteToken  string
}

// pageOwnerMessage is one plain message.
type pageOwnerMessage struct {
	Body, Age, AgeAt string
	BodyCut          bool
}

// pageMessageGroup is one row of the Messages tab: the messages with one
// subject from one agent, newest first. ID and Age are those of the newest.
type pageMessageGroup struct {
	ID, Title, From string
	Age, AgeAt      string
	Messages        []pageOwnerMessage
	// Action dismisses the messages that Keys names, or brings them back.
	// Keys holds only drawn messages, so a later one is never hidden unread.
	Action     string
	Keys       []string
	WriteToken string
}

// Payload is what a press on the row's button sends with its action.
func (g pageMessageGroup) Payload() (string, error) {
	raw, err := json.Marshal(messageKeys{Keys: g.Keys})
	return string(raw), err
}

// ActionLabel names the action, and how many messages it takes when the row
// holds more than one.
func (g pageMessageGroup) ActionLabel() string {
	label := "Dismiss"
	if g.Action == ActionRestoreMessages {
		label = "Bring back"
	}
	if len(g.Messages) > 1 {
		label += " " + pluralize(len(g.Keys), "message")
	}
	return label
}

// Count says how many messages the row holds, when it holds more than one.
func (g pageMessageGroup) Count() string {
	if len(g.Messages) < 2 {
		return ""
	}
	return pluralize(len(g.Messages), "message")
}

type pageInboxItem struct {
	QuestionKey, QuestionDigest      string
	GateKey, CheckThread             string
	DialogKey, DialogDigest          string
	DialogTool, DialogText           string
	DialogPermission, DialogFreeText bool
	TeamRequest                      bool
	AnswerAction                     string
	TeamRequestJSON                  string
	TeamRequestPrevious              string
	GateExternal, PermissionLearning bool
	ID, Prefix, Title, Summary       string
	Body                             string
	BodyNoun                         string
	BodyCut, BodyLong                bool
	// BodyLede is the start of a long body: the card shows four lines of it
	// and opens the whole text on a press.
	BodyLede string
	// KindWord names the kind in the byline of an item that is not a question.
	KindWord string
	// Wait takes the place of the age past a day: "waits 6 days", in the
	// colour of stopped work.
	Wait string
	// Gist is the end of the closed row: what the agent recommends, or the
	// answers the item takes.
	Gist string
	// Sides says that an option has a For or an Against line: the options
	// then stand in columns under those two words.
	Sides bool
	// ReadButton copies the command that reads the whole message; the
	// page offers it only for a body the board cut.
	ReadButton                                 *pageButton
	Thread                                     []pageOwnerThreadMessage
	ThreadOlder                                int
	LookFor, Effort                            string
	Links                                      []format.Link
	Kind, From                                 string
	FilterKind, FilterTeam                     string
	Age, AgeAt                                 string
	ReplyBy, ReplyByAt, ReplyIn, DeadlineLabel string
	Overdue, Blocking                          bool
	// Door carries the one-way-door mark: the page prints "One-way door"
	// beside the title, because the go the owner chooses cannot be undone.
	Door string
	// Unconfirmed marks an unconfirmed prompt item: its age is not proof
	// the prompt closed, and the meta line says "not confirmed".
	Unconfirmed bool
	// Link is the URL the owner acts through (a pull request's web page);
	// the row shows "Open pull request" instead of copy buttons.
	Link    string
	Options []pageOption
	// ReviewOptions are the page's answers to a review request: Approve and
	// Request changes.
	ReviewOptions []pageOption
	Audit         *pageOwnerAudit
	IfLater       string
	// Buttons are the visible copy actions: one per option, the recommended
	// first, then the free answer; a request without answers shows its read
	// command instead.
	Buttons []pageButton
	// Free is the command that sends an answer in the owner's own words.
	Free           *pageButton
	CanAcknowledge bool
	NoAnswer       string
	// Notes are facts the Details show as text, never links.
	Notes []Action
}

// AnswerTo names the agent that gets the answer in the sentences of the
// answer bar: the handle alone. The byline of the card says the team.
func (p pageInboxItem) AnswerTo() string {
	handle, _, _ := strings.Cut(p.From, " ")
	return handle
}

// FromTeam is what the byline says after the agent's handle: " in <team>".
func (p pageInboxItem) FromTeam() string {
	return strings.TrimPrefix(p.From, p.AnswerTo())
}

// ThreadCount counts the messages of the thread, the ones not shown too.
func (p pageInboxItem) ThreadCount() string {
	return pluralize(len(p.Thread)+p.ThreadOlder, "message")
}

type pageOption struct {
	DialogOption  int
	DialogSignoff bool
	// Letter is the option's place in the question, the same A, B, C the
	// text view prints.
	Letter         string
	Label, Summary string
	Recommended    bool
	// Default marks the option that starts chosen: the recommended one, never
	// on a one-way door.
	Default bool
	// Effect decides pagehide delivery. Empty and unknown values cancel.
	Effect          string
	PermissionWrite bool
	// Command sends this option from a terminal: the page offers it when its
	// own send was refused. ProjectFolder says it runs from the project folder.
	Command       string
	ProjectFolder bool
	// NeedsWords sends the owner's own words with the option.
	NeedsWords bool
	// Why is the agent's reason, inside the recommended option under WhyLabel.
	Why, WhyLabel string
	Pros, Cons    []string
}

// pageButton is a copy button. ProjectFolder says its command runs from the
// project folder; the page says so only when a copy or a send fails.
type pageButton struct {
	Label, Command string
	ProjectFolder  bool
}

type pageOwnerThreadMessage struct {
	From, Kind, Created, CreatedAt string
	Body                           string
	BodyCut                        bool
}

type pageOwnerAudit struct {
	Task, ReviewedEvent string
	Findings            []pageOwnerAuditFinding
}

type pageOwnerAuditFinding struct {
	Number, Index int
	Label, Link   string
	Summary       string
}

// ownerMessagesRead is the read command under the plain message cards: the
// drain of the owner's unread mail in every session that has a card, the
// base root included, in session order. Each session's command is its own
// subshell joined with ";", so one failed read does not stop the next.
func ownerMessagesRead(inbox Inbox) string {
	reads := map[string]*Action{}
	rows := slices.Clone(inbox.Mail)
	if inbox.OldMail != nil {
		rows = append(rows, inbox.OldMail.Rows...)
	}
	for _, mail := range rows {
		reads[mail.Session] = mail.pageRead
	}
	var sessions []string
	add := func(session string) {
		if reads[session] != nil && !slices.Contains(sessions, session) {
			sessions = append(sessions, session)
		}
	}
	for _, message := range inbox.messages {
		add(message.teamSession)
	}
	for session := range inbox.mailMore {
		add(session)
	}
	slices.Sort(sessions)
	commands := make([]string, len(sessions))
	for i, session := range sessions {
		commands[i] = reads[session].Command
	}
	return strings.Join(commands, "; ")
}

// ownerMessagesNote is the read line under the message cards. Unread mail
// with no card is counted there, so it is never without a sign.
func ownerMessagesNote(cards bool, more int) string {
	switch {
	case more == 0 && cards:
		return "Read these messages in your terminal."
	case more == 0:
		return ""
	case cards:
		return "Read these messages in your terminal, and " + pluralize(more, "more unread message") + "."
	case more == 1:
		return "1 unread message for you. Read it in your terminal."
	default:
		return pluralize(more, "unread message") + " for you. Read them in your terminal."
	}
}

// copyLabel is the text of a Copy button for an action. Some action labels
// already start with "Copy" (an overrule); the rest get it in front.
func copyLabel(label string) string {
	label = clean(label)
	if strings.HasPrefix(label, "Copy ") {
		return label
	}
	return "Copy " + strings.ToLower(label[:min(len(label), 1)]) + label[min(len(label), 1):]
}

// inboxAnchor is the element id of an owner item on the page, which the Flow
// strip links to. Item ids carry slashes and source text, so they are hashed.
func inboxAnchor(id string) string {
	sum := sha256.Sum256([]byte(id))
	return "inbox-" + base64.RawURLEncoding.EncodeToString(sum[:12])
}

// decidedViewLimit bounds the "Decided without you" group: the newest rows,
// then one line for the rest.
const decidedViewLimit = 10

func buildDecidedPage(rec DecidedRecord, now time.Time) pageDecided {
	pd := pageDecided{ID: inboxAnchor("decided/" + rec.ID), Title: cleanTitle(rec.Title), Summary: clean(rec.Summary), From: clean(rec.From), Chose: clean(rec.Decided), Undo: clean(rec.Undo), TaskRef: clean(rec.TaskRef), Replied: clean(rec.Replied), RepliedAge: clean(rec.RepliedAge), NoOverrule: clean(rec.NoOverrule)}
	if pd.Title == "" {
		pd.Title = pd.From + " decided"
	}
	if !rec.Since.IsZero() {
		pd.Age, pd.AgeAt = age(now.Sub(rec.Since))+" ago", rec.Since.Format(time.RFC3339)
	}
	var notChosen []string
	for _, label := range rec.NotTaken {
		pd.Options = append(pd.Options, clean(label))
		notChosen = append(notChosen, "\""+clean(label)+"\"")
	}
	pd.NotChosen = strings.Join(notChosen, ", ")
	if len(rec.Overrule) > 0 {
		pd.OverruleKey = rec.ID
		if !rec.overruleUntil.IsZero() {
			pd.Until, pd.UntilAt = clockWords(rec.overruleUntil), rec.overruleUntil.Format(time.RFC3339)
		}
	}
	for _, a := range rec.Overrule {
		pd.Buttons = append(pd.Buttons, pageButton{Label: a.Label, Command: a.Command, ProjectFolder: a.ProjectHint() != ""})
		pd.Commands = append(pd.Commands, a)
	}
	if rec.Read != nil {
		pd.CheckThread = rec.Read.Command
		pd.Commands = append(pd.Commands, *rec.Read)
	}
	return pd
}

func ownerItemFilterKind(it OwnerItem) string {
	switch {
	case it.teamRequest != nil || it.Kind == "team_request":
		return "decision"
	case it.ToolApproval != nil || it.Kind == "tool_approval":
		return "approval"
	case it.dialog != nil || it.permissionLearning || it.Kind == "permission" || it.Kind == "prompt":
		return "permission"
	case it.Kind == "decision":
		return "decision"
	case it.Kind == "question" || it.Kind == "todo":
		return "question"
	case it.Kind == "review_request":
		return "review"
	case it.Kind == "task" || it.Kind == "bead":
		return "task"
	default:
		return ""
	}
}

// inboxTeamKey is the team filter key a card and its chip share. It goes into
// HTML attributes and the ?team= URL, so it is cleaned like display text: a
// session name cannot carry a control character or line separator into the
// page. Card and chip clean the same way, so they still match.
func inboxTeamKey(session string) string { return clean(session) }

type pageOwnerFollow struct {
	ID, Writer, Agent, Session, Kind, Subject, State, StateLabel, Reason string
	Since, RequestBody, ResultID, ResultBody, ResultFrom, ResultAt       string
	BylineAgent, BylineVerb                                              string
	CanGotIt                                                             bool
}

func ownerFollowsHTMLPage(follows []OwnerFollow, now time.Time) []pageOwnerFollow {
	rows := make([]pageOwnerFollow, 0, len(follows))
	for _, follow := range follows {
		row := pageOwnerFollow{
			ID: follow.ID, Writer: clean(follow.Writer), Session: clean(follow.Session),
			Kind: follow.Kind, Subject: cleanTitle(follow.Subject), State: follow.State,
			Reason: clean(follow.Reason), Since: age(now.Sub(follow.Since)) + " ago",
			RequestBody: teamMaskText(picture.RedactBody(follow.RequestBody)), ResultID: follow.ResultID,
			ResultBody: teamMaskText(picture.RedactBody(follow.ResultBody)), ResultFrom: clean(follow.ResultFrom),
			CanGotIt:    follow.State == "result" && follow.ResultID != "",
			StateLabel:  map[string]string{"result": "Done", "following": "In progress", "cannot_tell": "Cannot tell"}[follow.State],
			BylineAgent: clean(follow.Writer), BylineVerb: "promised",
		}
		if follow.Kind == "request" {
			row.BylineAgent = clean(follow.Agent)
			row.BylineVerb = "asked"
		}
		if !follow.ResultAt.IsZero() {
			row.ResultAt = age(now.Sub(follow.ResultAt)) + " ago"
		}
		rows = append(rows, row)
	}
	return rows
}

func buildInboxHTMLPage(m Model, writeToken string, available map[string]bool) pageInbox {
	now := m.GeneratedAt
	inbox := m.Inbox
	inbox.Items = pageOwnerItems(&m, bindDisplayedQuestionDigests(inbox.Items))
	inbox.messages = pageOwnerMessages(&m, inbox.messages)
	inbox.dismissed = pageOwnerMessages(&m, inbox.dismissed)
	inbox.Answered = pageOwnerAnswered(&m, inbox.Answered)
	if inbox.Older != nil {
		older := *inbox.Older
		older.Owner = pageOwnerItems(&m, bindDisplayedQuestionDigests(older.Owner))
		inbox.Older = &older
	}
	p := buildInboxPage(inbox, now)
	p.Follows = ownerFollowsHTMLPage(m.Inbox.Follows, now)
	p.FollowReadError = m.Inbox.FollowReadError
	p.WriteToken = writeToken
	prepareInboxTemplateItems(&p, writeToken)
	p.HasTeams = available["teams"]
	// All counts the items. A plain message is on the Messages tab.
	p.Filters = append(p.Filters, pageInboxFilter{Kind: "all", Label: "All", Count: p.Count})
	for _, kind := range []struct{ id, label string }{{"decision", "Decisions"}, {"question", "Questions"}, {"approval", "Approvals"}, {"permission", "Permissions"}, {"review", "Reviews"}, {"task", "Tasks"}} {
		filter := pageInboxFilter{Kind: kind.id, Label: kind.label}
		for _, item := range m.Inbox.Items {
			if ownerItemFilterKind(item) == kind.id {
				filter.Count++
			}
		}
		p.Filters = append(p.Filters, filter)
	}
	// Every open team is in the team select, so a team link (?team=) finds
	// one even with nothing waiting. Items and the select share one key; the
	// base root is not a team and gets none.
	chips := map[string]int{}
	chip := func(key, label string) int {
		i, ok := chips[key]
		if !ok {
			i = len(p.TeamFilters)
			chips[key] = i
			p.TeamFilters = append(p.TeamFilters, pageInboxTeamFilter{Session: key, Label: label})
		}
		return i
	}
	for _, open := range openTeamSessions(m.TeamPage.Sessions) {
		if key := inboxTeamKey(open.Session); key != "" {
			label := clean(open.Name)
			if label == "" {
				label = key
			}
			chip(key, label)
		}
	}
	for _, item := range m.Inbox.Items {
		if key := inboxTeamKey(item.teamSession); key != "" {
			p.TeamFilters[chip(key, ownerItemTeamLabel(item))].Count++
		}
	}
	// The sort comes last: it moves chips away from the indexes in chips.
	// The team with the most waiting items comes first.
	sort.Slice(p.TeamFilters, func(i, j int) bool {
		if p.TeamFilters[i].Count != p.TeamFilters[j].Count {
			return p.TeamFilters[i].Count > p.TeamFilters[j].Count
		}
		if p.TeamFilters[i].Label != p.TeamFilters[j].Label {
			return p.TeamFilters[i].Label < p.TeamFilters[j].Label
		}
		return p.TeamFilters[i].Session < p.TeamFilters[j].Session
	})
	// The line of the items past the row limit names the filters, so they
	// show with it.
	p.ShowFilters = p.Count > inboxPlainLimit || len(p.TeamFilters) > 1 || p.More != ""
	betweenRequests := make([]Request, 0, len(m.Requests.Recent)+len(m.Requests.Undated))
	betweenRequests = append(betweenRequests, m.Requests.Recent...)
	betweenRequests = append(betweenRequests, m.Requests.Undated...)
	p.OpenBetween, p.RepliedBetween, p.ClosedBetween, p.UnknownBetween = buildInboxBetween(betweenRequests, now)
	p.BetweenOpen, p.BetweenReplied, p.BetweenClosed, p.BetweenUnknown = len(p.OpenBetween), len(p.RepliedBetween), len(p.ClosedBetween), len(p.UnknownBetween)
	for _, rows := range [][]InboxBetweenRow{p.OpenBetween, p.RepliedBetween, p.ClosedBetween, p.UnknownBetween} {
		for i := range rows {
			rows[i].ID = inboxAnchor("between/" + rows[i].ID)
			if !p.HasTeams {
				rows[i].TeamLink = ""
			}
		}
	}
	if m.Followed != nil {
		p.Elsewhere = buildElsewherePage(m.Followed)
	}
	return p
}

func buildElsewherePage(v *FollowedView) *pageElsewhere {
	out := &pageElsewhere{
		ReadError: v.ReadError,
		CutNotes:  v.CutNotes,
		Empty:     v.Empty,
	}
	for _, it := range v.Items {
		row := pageElsewhereItem{
			Title:      it.Title,
			Repo:       it.Repo,
			Number:     it.Number,
			Private:    it.Private,
			Event:      it.Event,
			URL:        it.URL,
			HistoryCut: it.HistoryCut,
		}
		if !it.EventAt.IsZero() {
			row.EventAt = it.EventAt.UTC().Format(time.RFC3339)
			row.EventTime = it.EventAt.UTC().Format(followedTime)
		}
		out.Items = append(out.Items, row)
	}
	return out
}

// inboxPlainLimit is how many items Waiting shows with no filter above them.
const inboxPlainLimit = 7

// inboxLead is the lead fact of the Inbox, from the counts alone: how many
// items wait, then how many of them block work and how many are one-way
// doors. A part that is zero is left out. With nothing waiting, lastAnswer
// is the age of the owner's newest answer, "" when the page holds none.
func inboxLead(items, blocking, doors int, lastAnswer string) (lead, rest string) {
	switch items {
	case 0:
		if lastAnswer != "" {
			rest = "Your last answer was " + lastAnswer + " ago."
		}
		return "Nothing waits on you.", rest
	case 1:
		lead = "1 waits on you."
		switch {
		case blocking == 1 && doors == 1:
			rest = "It blocks work, and it is a one-way door."
		case blocking == 1:
			rest = "It blocks work."
		case doors == 1:
			rest = "It is a one-way door."
		}
		return lead, rest
	}
	lead = strconv.Itoa(items) + " wait on you."
	var parts []string
	switch {
	case blocking == 1:
		parts = append(parts, "1 blocks work")
	case blocking > 1:
		parts = append(parts, strconv.Itoa(blocking)+" block work")
	}
	switch {
	case doors == 1:
		parts = append(parts, "1 is a one-way door")
	case doors > 1:
		parts = append(parts, strconv.Itoa(doors)+" are one-way doors")
	}
	if len(parts) > 0 {
		rest = strings.ToUpper(parts[0][:1]) + parts[0][1:]
		if len(parts) > 1 {
			rest += ", and " + parts[1]
		}
		rest += "."
	}
	return lead, rest
}

func buildInboxPage(inbox Inbox, now time.Time) pageInbox {
	p := pageInbox{Count: len(inbox.Items)}
	if inbox.ToolApprovalsUnavailable {
		p.GateWarning = toolApprovalsUnavailableNotice()
	}
	if inbox.DialogsUnavailable {
		p.DialogWarning = "Some agent dialogs could not be read. Healthy cards are shown; any missing prompt must be answered in its terminal."
	}
	blocking, doors := 0, 0
	for i, it := range inbox.Items {
		item := newInboxTemplateItem(it, now)
		item.BeyondLimit = i >= viewLimit
		item.Open = i == 0
		p.Items = append(p.Items, item)
		if item.Blocking {
			blocking++
		}
		if item.Door != "" {
			doors++
		}
	}
	if n := max(0, len(inbox.Items)-viewLimit); n > 0 {
		// The page names no command: a kind chip or a team shows the rest.
		p.MoreCount = n
		p.More = pluralize(n, "more item")
	}
	lastAnswer := ""
	for _, it := range inbox.Answered {
		thread := it.thread
		// The thread keeps only what the row does not already show whole: not
		// the question, and not an answer whose words are its line and note.
		shown := strings.Join(strings.Fields(it.Answer+"\n"+it.answerNote), " ")
		thread = slices.DeleteFunc(slices.Clone(thread), func(message OwnerThreadMessage) bool {
			return it.body != "" && message.key == it.bodyKey ||
				message.key == it.ID && !message.BodyCut && strings.Join(strings.Fields(message.Body), " ") == shown
		})
		if len(thread) == 0 && len(it.thread) > 0 && it.threadOlder == 0 {
			it.Read = nil
		}
		chosen, _ := ownerask.DecisionLabel(it.options, firstLine(it.Answer))
		pa := pageAnswered{ID: inboxAnchor("answered/" + it.ID), Title: cleanTitle(it.Title), Answer: clean(it.Answer), From: clean(it.From), AnsweredAt: it.AnsweredAt.Format(time.RFC3339), AnsweredAge: age(now.Sub(it.AnsweredAt)) + " ago", Read: it.Read, SettledInChat: it.settledInChat, Thread: pageThread(thread), ThreadOlder: it.threadOlder,
			Body: it.body, BodyCut: it.bodyCut, AnswerNote: clean(it.answerNote)}
		pa.BodyLede, pa.BodyLong = questionLede(it.body)
		for _, option := range it.options {
			pa.Options = append(pa.Options, pageAnsweredOption{Label: clean(option.Label), Chosen: option.Label == chosen})
		}
		if !it.journalOnly {
			pa.ReadStatus = "Delivered, not read yet"
			if pa.From != "" {
				pa.ReadStatus = "Delivered to " + pa.From + ", not read yet"
			}
			if it.ReadBy != "" {
				pa.ReadStatus = "Read by " + clean(it.ReadBy)
				pa.ReadAt = it.ReadAt.Format(time.RFC3339)
				pa.ReadAge = age(now.Sub(it.ReadAt)) + " ago"
			}
		}
		// The rows are newest first: the first answer of the owner is the last one.
		if lastAnswer == "" && !it.settledInChat {
			lastAnswer = age(now.Sub(it.AnsweredAt))
		}
		if len(p.Answered) < answeredViewLimit {
			p.Answered = append(p.Answered, pa)
		} else {
			p.AnsweredMore = append(p.AnsweredMore, pa)
		}
	}
	p.Lead, p.Rest = inboxLead(len(inbox.Items), blocking, doors, lastAnswer)
	// The newest rows are open; the rest of the window sit in one closed
	// disclosure, so the page holds every row of the window and stays short.
	p.DecidedWindow = decidedWindowFor(inbox)
	if inbox.AwayUntil != nil {
		p.AwayUntil = clockWords(*inbox.AwayUntil)
		p.AwayID = inbox.awayID
		p.AwayUntilAt = inbox.AwayUntil.Format(time.RFC3339Nano)
	}
	regularDecided := make([]DecidedRecord, 0, len(inbox.Decided))
	for _, rec := range inbox.Decided {
		if rec.Away {
			p.DecidedAway = append(p.DecidedAway, buildDecidedPage(rec, now))
		} else {
			regularDecided = append(regularDecided, rec)
		}
	}
	shownDecided := regularDecided[:min(len(regularDecided), decidedViewLimit)]
	for _, rec := range shownDecided {
		p.Decided = append(p.Decided, buildDecidedPage(rec, now))
	}
	for _, rec := range regularDecided[len(p.Decided):] {
		p.DecidedMore = append(p.DecidedMore, buildDecidedPage(rec, now))
	}
	p.Messages = messageGroups(inbox.messages, ActionDismissMessages, now)
	p.Dismissed = messageGroups(inbox.dismissed, ActionRestoreMessages, now)
	p.DismissedMore = inbox.dismissedMore
	p.DismissedCount = len(inbox.dismissed) + inbox.dismissedMore
	p.MessagesRead = ownerMessagesRead(inbox)
	more := 0
	for _, n := range inbox.mailMore {
		more += n
	}
	p.MessagesNote = ownerMessagesNote(len(p.Messages) > 0, more)
	p.MessageCount = len(inbox.messages) + more
	if inbox.Older != nil {
		older := &pageOlderObligations{Window: formatConfiguredDuration(inbox.Older.Window), Total: inbox.Older.Total, Live: inbox.Older.Live, OffOrDormant: inbox.Older.OffOrDormant, Unknown: inbox.Older.Unknown, Agents: inbox.Older.Agents}
		for _, it := range inbox.Older.Owner {
			older.Owner = append(older.Owner, newInboxTemplateItem(it, now))
		}
		p.Older = older
	}
	return p
}

// messageGroups makes one row for each subject of each agent, in the order of
// its newest message; every message of the row can be read in it.
func messageGroups(messages []OwnerMessage, action string, now time.Time) []pageMessageGroup {
	var rows []pageMessageGroup
	groups := map[[2]string]int{}
	for _, message := range messages {
		pm := pageOwnerMessage{Body: message.Body, BodyCut: message.BodyCut}
		if !message.Since.IsZero() {
			pm.Age, pm.AgeAt = age(now.Sub(message.Since))+" ago", message.Since.Format(time.RFC3339)
		}
		from := clean(message.From)
		title := cleanTitle(message.Subject)
		if title == "" {
			title = "Message from " + from
		}
		i, ok := groups[[2]string{from, title}]
		if !ok {
			i = len(rows)
			groups[[2]string{from, title}] = i
			rows = append(rows, pageMessageGroup{ID: inboxAnchor("message/" + message.Key), Title: title, From: from, Age: pm.Age, AgeAt: pm.AgeAt, Action: action})
		}
		rows[i].Messages = append(rows[i].Messages, pm)
		if message.dismissible && len(rows[i].Keys) < messageKeysMax {
			rows[i].Keys = append(rows[i].Keys, message.bodyKey)
		}
	}
	return rows
}

// formatConfiguredDuration preserves whole time units: age(d) is for elapsed
// ages, not for a configured cutoff such as an hour and a half.
func formatConfiguredDuration(raw string) string {
	d, err := time.ParseDuration(raw)
	if err != nil || d != d.Truncate(time.Second) {
		return raw
	}
	days := int(d / (24 * time.Hour))
	hours, minutes, seconds := int(d/time.Hour)%24, int(d/time.Minute)%60, int(d/time.Second)%60
	var words []string
	if days > 0 {
		words = append(words, strconv.Itoa(days)+" d")
	}
	if hours > 0 {
		words = append(words, strconv.Itoa(hours)+" h")
	}
	if minutes > 0 {
		words = append(words, strconv.Itoa(minutes)+" min")
	}
	if seconds > 0 || len(words) == 0 {
		words = append(words, strconv.Itoa(seconds)+" s")
	}
	return strings.Join(words, " ")
}

func inboxHTMLTarget(target string) string {
	if target == "view-inbox" {
		return "inbox"
	}
	return target
}

// pageThread gives a thread the words the page draws it with.
func pageThread(thread []OwnerThreadMessage) []pageOwnerThreadMessage {
	var out []pageOwnerThreadMessage
	for _, message := range thread {
		out = append(out, pageOwnerThreadMessage{From: clean(message.From), Kind: kindWord(clean(message.Kind), false), Created: cmp.Or(clockText(message.Created), message.Created), CreatedAt: message.Created, Body: message.Body, BodyCut: message.BodyCut})
	}
	return out
}

func buildInboxItem(it OwnerItem, now time.Time) pageInboxItem {
	pi := pageInboxItem{ID: inboxAnchor(it.ID), Summary: clean(it.Summary), Body: it.Body, BodyCut: it.BodyCut, ThreadOlder: it.ThreadOlder, LookFor: clean(it.LookFor), Effort: triageEffortWords(it.Effort), Links: it.Links, From: clean(it.From), Blocking: it.Blocking, IfLater: clean(it.IfLater), NoAnswer: clean(it.NoAnswer), PermissionLearning: it.permissionLearning}
	// Only a one-way door is marked and signed; a two-way door is the
	// ordinary case and reads like a card with no door label.
	if it.Door == DoorOneWay {
		pi.Door = DoorOneWay
	}
	pi.BodyLede, pi.BodyLong = questionLede(it.Body)
	pi.BodyNoun = "question"
	switch it.Kind {
	case format.KindReviewRequest:
		pi.BodyNoun = "request"
	case format.KindTodo:
		pi.BodyNoun = "task"
	}
	pi.Thread = pageThread(it.Thread)
	if it.teamRequest != nil {
		pi.AnswerAction = ActionTeamCreate
		pi.TeamRequest = true
		pi.TeamRequestJSON = teamRequestPublicJSON(it.teamRequest.TeamRequest.Request)
		pi.TeamRequestPrevious = clean(it.teamRequestPrevious)
	}
	if (it.question != nil && it.Read != nil || it.teamRequest != nil && teamRequestAnswerable(*it.teamRequest)) && !it.signoffUnavailable {
		pi.QuestionKey = it.ID
		if it.Read != nil {
			pi.CheckThread = it.Read.Command
		}
		if it.Door == DoorOneWay {
			pi.QuestionDigest = it.displayedDigest
		}
	}
	if it.question != nil && it.question.IsReview() {
		pi.ReviewOptions = []pageOption{
			{Letter: "A", Label: reviewApprove, Summary: "Tells the requester the change can go."},
			{Letter: "B", Label: reviewRequestChanges, Summary: "Your words say what to change.", NeedsWords: true},
		}
	}
	// A review whose requester sits in the base root has no command to copy.
	if it.Kind == format.KindReviewRequest && it.NoAnswer == baseRootRequesterReason {
		pi.NoAnswer = "Answer this review in the terminal."
	}
	if it.Audit != nil {
		pi.Audit = &pageOwnerAudit{Task: it.Audit.Task, ReviewedEvent: it.Audit.ReviewedEvent}
		reviewLink := ""
		if it.Audit.review != nil {
			reviewLink = "review?event=" + url.QueryEscape(it.Audit.ReviewedEvent) + "&session=" + url.QueryEscape(it.Audit.Session)
		}
		for _, finding := range it.Audit.Findings {
			brief := "Not in the brief"
			if finding.InBrief {
				brief = "The brief asked for this"
			}
			name, _ := reviewaudit.MissName(finding.Miss)
			label := finding.Severity + " / " + name + " · " + brief
			pi.Audit.Findings = append(pi.Audit.Findings, pageOwnerAuditFinding{Number: finding.Index + 1, Index: finding.Index, Label: label, Link: reviewLink, Summary: finding.Summary})
		}
		if it.question != nil {
			answer := it.question.copy(projectIdentityCache{}, "complete: review audit", format.KindDecision, "Owner review dispositions.")
			answer.Argv = append(answer.Argv, "--labels", "done", "--context", "@dispositions.json")
			answer.Command += " --labels done --context @dispositions.json"
			it.Answer = []Action{answer}
		}
	}
	pi.Prefix, pi.Title = commitPrefix(cleanTitle(it.Title))
	if pi.Title == "" {
		pi.Title = clean(it.ID)
	}
	// The card label is sentence case: "Question", "Review request".
	if kind := kindWord(clean(it.Kind), false); kind != "" {
		pi.Kind = sentenceCase(kind)
	}
	if it.toolApprovalID != "" {
		pi.GateKey = it.toolApprovalID
		pi.Kind = "Tool approval"
		pi.GateExternal = it.ToolApproval != nil && it.ToolApproval.External
	}
	if it.dialog != nil {
		pi.DialogKey, pi.DialogDigest = it.ID, it.dialog.Digest
		pi.DialogTool, pi.DialogText = it.dialog.ApprovalTool, it.dialog.ApprovalText
		pi.DialogPermission, pi.DialogFreeText = it.dialog.Permission, it.dialog.FreeText
	}
	if it.Bead != "" {
		pi.Kind = "Bead " + clean(it.Bead)
	}
	pi.Age = "age unknown"
	if !it.Since.IsZero() {
		waited := now.Sub(it.Since)
		pi.Age, pi.AgeAt = age(waited)+" ago", it.Since.Format(time.RFC3339)
		// Past a day the age is a wait: work stands still for it.
		if waited > 24*time.Hour {
			pi.Wait = "waits " + strings.Replace(age(waited), " d", " days", 1)
		}
	}
	// A question needs no kind word: the title asks. Any other kind says
	// what it is.
	if pi.Kind != "Question" {
		pi.KindWord = pi.Kind
	}
	pi.Unconfirmed = it.Kind == "prompt" && !it.Blocking
	if it.ReplyBy != nil {
		pi.ReplyBy, pi.ReplyByAt = clockWords(*it.ReplyBy), it.ReplyBy.Format(time.RFC3339)
		pi.Overdue = it.ReplyBy.Before(now)
		pi.ReplyIn = deadlineDistance(*it.ReplyBy, now)
		pi.DeadlineLabel = deadlineLabel(it.ruling)
	}
	answers := map[string]Action{}
	var free, acknowledge []Action
	for _, a := range it.Answer {
		switch {
		case strings.HasPrefix(a.Label, "answer "):
			answers[a.Label] = a
		case strings.HasPrefix(a.Label, "complete: "):
			free = append(free, a)
		default:
			acknowledge = append(acknowledge, a)
		}
	}
	// The option boxes keep the question's order, so a box's letter is the
	// letter the text view prints. The copy buttons lead with the recommended
	// option, then the others in the question's order.
	var ordered []OwnerOption
	for _, o := range it.Options {
		if o.Label == it.Recommended {
			ordered = append([]OwnerOption{o}, ordered...)
		} else {
			ordered = append(ordered, o)
		}
	}
	for i, o := range it.Options {
		dialogOption := 0
		if it.dialog != nil && i < len(it.dialog.OptionNumbers) {
			dialogOption = it.dialog.OptionNumbers[i]
		}
		label := clean(o.Label)
		effect := o.Effect
		if effect != format.DecisionEffectAllow && effect != format.DecisionEffectDeny {
			effect = ""
		}
		signedDialog := it.dialog != nil && it.dialog.ApprovalText != "" && it.dialog.ApprovalTool != "" && dialogOption != 0 && strconv.Itoa(dialogOption) == it.dialog.ApprovalOption && o.Label == it.dialog.ApprovalLabel
		po := pageOption{DialogOption: dialogOption, DialogSignoff: signedDialog, Letter: optionLetter(i), Label: label, Effect: effect, Summary: clean(o.Summary), Recommended: o.Label == it.Recommended, PermissionWrite: it.permissionLearning && o.Label == permlearn.WriteDecisionLabel()}
		if po.Recommended {
			if po.Why = clean(it.Why); po.Why != "" {
				po.WhyLabel = "Why " + cmp.Or(pi.AnswerTo(), "the agent") + " recommends it:"
			}
			po.Default = pi.Door != DoorOneWay
		}
		if a, ok := answers["answer "+o.Label]; ok {
			po.Command, po.ProjectFolder = a.Command, a.ProjectHint() != ""
		}
		for _, s := range o.Pros {
			po.Pros = append(po.Pros, clean(s))
		}
		for _, s := range o.Cons {
			po.Cons = append(po.Cons, clean(s))
		}
		pi.Sides = pi.Sides || len(po.Pros)+len(po.Cons) > 0
		pi.Options = append(pi.Options, po)
	}
	for _, o := range ordered {
		if a, ok := answers["answer "+o.Label]; ok {
			pi.Buttons = append(pi.Buttons, pageButton{Label: "Copy answer: " + clean(o.Label), Command: a.Command, ProjectFolder: a.ProjectHint() != ""})
		}
	}
	if len(free) > 0 {
		pi.Free = &pageButton{Command: free[0].Command, ProjectFolder: free[0].ProjectHint() != ""}
	}
	for _, a := range free {
		label := "Copy answer"
		if len(it.Options) > 0 {
			label = "Copy free answer"
		}
		pi.Buttons = append(pi.Buttons, pageButton{Label: label, Command: a.Command, ProjectFolder: a.ProjectHint() != ""})
	}
	// A one-way card is answered only with a signed choice, so it has no
	// Acknowledge: a status reply there would take the sign-off path and fail.
	pi.CanAcknowledge = len(acknowledge) > 0 && pi.Door != DoorOneWay && pi.ReviewOptions == nil
	pi.Notes = it.Notes
	if it.Link != "" {
		pi.Link = it.Link
	}
	if it.Read != nil {
		read := pageButton{Label: copyLabel(it.Read.Label), Command: it.Read.Command}
		pi.ReadButton = &read
	}
	pi.Gist = inboxGist(pi)
	return pi
}

// inboxGist is the end of a closed row: the option the agent recommends, the
// two answers of a two-option item, the count of a longer list, or the
// item's own sentence when it has no option.
func inboxGist(pi pageInboxItem) string {
	options := pi.Options
	if len(options) == 0 {
		options = pi.ReviewOptions
	}
	for _, o := range options {
		if o.Recommended {
			return "recommends " + o.Letter + ", " + o.Label
		}
	}
	switch {
	case len(options) == 2:
		return options[0].Label + " or " + options[1].Label
	case len(options) > 2:
		return pluralize(len(options), "option") + ", no recommendation"
	case pi.Free != nil:
		return "asks for your words"
	default:
		return pi.Summary
	}
}

// questionLineRunes is the length of one line of question text on the page,
// and questionLedeLines the lines an item shows before "Read the whole
// question".
const (
	questionLineRunes = 80
	questionLedeLines = 4
)

// questionLede returns the first lines of a body that is longer than the item
// shows at first, and true. A body that fits returns "" and false. The lede
// ends at the end of a line when it has two lines or more by then, and it
// never ends with a heading that has no text under it.
func questionLede(body string) (string, bool) {
	left := questionLedeLines
	var lede []string
	for line := range strings.SplitSeq(body, "\n") {
		runes := []rune(line)
		need := max(1, (len(runes)+questionLineRunes-1)/questionLineRunes)
		if need <= left {
			lede = append(lede, line)
			left -= need
			continue
		}
		if questionLedeLines-left < 2 {
			return strings.Join(append(lede, strings.TrimRight(string(runes[:left*questionLineRunes]), " ")+"…"), "\n"), true
		}
		for len(lede) > 1 && (strings.TrimSpace(lede[len(lede)-1]) == "" || strings.HasPrefix(lede[len(lede)-1], "#")) {
			lede = lede[:len(lede)-1]
		}
		return strings.Join(lede, "\n"), true
	}
	return "", false
}

func triageEffortWords(effort string) string {
	switch effort {
	case "glance":
		return "about 1 min"
	case "minutes":
		return "about 5 min"
	case "deep":
		return "15 min or more"
	default:
		return ""
	}
}

// ownerItemTeamLabel names the team an owner item belongs to: its team
// record name, else its session label.
func ownerItemTeamLabel(it OwnerItem) string {
	if it.teamName != "" {
		return clean(it.teamName)
	}
	return clean(sessionLabel(it.teamSession))
}
