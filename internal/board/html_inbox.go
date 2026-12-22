package board

import (
	"crypto/sha256"
	"encoding/base64"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/reviewaudit"
)

func actionButtonLabel(action Action, label string) string {
	if hint := action.ProjectHint(); hint != "" {
		return label + " (" + hint + ")"
	}
	return label
}

// pageInbox is the Inbox view. The default shows the first viewLimit owner
// items; every item stays in the document so a type filter can show all its
// matches. More counts the rows hidden only from that default.
type pageInbox struct {
	Headline, More string
	GateWarning    string
	DialogWarning  string
	Count          int
	Items          []inboxTemplateItem
	Older          *pageOlderObligations
	Answered       []pageAnswered
	Decided        []pageDecided
	DecidedWindow  string
	DecidedMore    []pageDecided
	AwayUntil      string
	AwayID         string
	AwayUntilAt    string
	DecidedAway    []pageDecided
	Mail           []pageMail
	Filters        []pageInboxFilter
	MailUnread     int
	Oldest         string
	TeamCount      int
	Progress       int
	NeedsLook      int
	BetweenOpen    int
	BetweenReplied int
	BetweenUnknown int
	BetweenClosed  int
	OpenBetween    []InboxBetweenRow
	RepliedBetween []InboxBetweenRow
	ClosedBetween  []InboxBetweenRow
	UnknownBetween []InboxBetweenRow
	HasTeams       bool
	HasWork        bool
	// OldMail is the unread mail older than the mail split age, folded to
	// one line; MaxAge names that age.
	OldMail *pageOldMail
	MaxAge  string
	// shown holds the anchors of the rendered items.
	shown map[string]bool
}

type pageInboxFilter struct {
	Kind, Label string
	Count       int
}

type inboxTemplateItem struct {
	pageInboxItem
	WriteToken  string
	AnswerLimit string
	BeyondLimit bool
}

type pageOlderObligations struct {
	Window       string
	Total        int
	Owner        []inboxTemplateItem
	Live         int
	OffOrDormant int
	Unknown      int
	Agents       []OlderAgent
}

func newInboxTemplateItem(it OwnerItem, now time.Time, writeToken string, answerLimit string) inboxTemplateItem {
	item := buildInboxItem(it, now)
	item.FilterKind = ownerItemFilterKind(it)
	return inboxTemplateItem{pageInboxItem: item, WriteToken: writeToken, AnswerLimit: answerLimit}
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
}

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
	Buttons                  []pageButton
	Commands                 []Action
	CheckThread              string
	// OverruleKey is the record key the live page posts. It carries no
	// route: the served action resolves the record again.
	OverruleKey string
}

// pageOldMail is the folded line for unread mail older than the split age;
// Rows holds one row per old session with its read command.
type pageOldMail struct {
	Sessions, Unread int
	Oldest           string
	Rows             []pageOldMailRow
}

// pageOldMailRow is one old session's folded mail line.
type pageOldMailRow struct {
	Session string
	Unread  int
	Oldest  string
	Read    *Action
}

type pageInboxItem struct {
	QuestionKey, GateKey, CheckThread          string
	DialogKey, DialogDigest                    string
	DialogTool, DialogText                     string
	DialogPermission, DialogFreeText           bool
	GateExternal, PermissionLearning           bool
	ID, Prefix, Title, Summary                 string
	LookFor, Effort                            string
	Links                                      []format.Link
	Kind, From                                 string
	FilterKind                                 string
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
	Audit   *pageOwnerAudit
	IfLater string
	// Buttons are the visible copy actions: one per option, the recommended
	// first, then the free answer; a request without answers shows its read
	// command instead.
	Buttons  []pageButton
	NoAnswer string
	// Notes are facts the Details show as text, never links.
	Notes []Action
	// Commands are every command of the item as selectable fields, so a
	// failed copy has a field to select.
	Commands []Action
}

type pageOption struct {
	DialogOption   int
	DialogSignoff  bool
	Label, Summary string
	Recommended    bool
	// Effect decides pagehide delivery. Empty and unknown values cancel.
	Effect string
	// Deny makes keyboard Enter require a digit for denial or an unknown effect.
	Deny            bool
	PermissionWrite bool
	Why             string
	Pros, Cons      []string
}

type pageButton struct{ Label, Command string }

type pageOwnerAudit struct {
	Task, ReviewedEvent string
	Findings            []pageOwnerAuditFinding
}

type pageOwnerAuditFinding struct {
	Number, Index int
	Label, Link   string
	Summary       string
}

type pageMail struct {
	ID, Session, Counts string
	Read                *Action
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
	}
	for _, a := range rec.Overrule {
		pd.Buttons = append(pd.Buttons, pageButton{Label: actionButtonLabel(a, a.Label), Command: a.Command})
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

func buildInboxHTMLPage(m Model, writeToken string, available map[string]bool) pageInbox {
	now := m.GeneratedAt
	p := buildInboxPage(m.Inbox, now)
	for i := range p.Items {
		p.Items[i].WriteToken = writeToken
	}
	if p.Older != nil {
		for i := range p.Older.Owner {
			p.Older.Owner[i].WriteToken = writeToken
		}
	}
	p.HasTeams, p.HasWork = available["teams"], available["work"]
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
	var oldest time.Time
	for _, item := range m.Inbox.Items {
		if item.Since.IsZero() {
			continue
		}
		if oldest.IsZero() || item.Since.Before(oldest) {
			oldest = item.Since
		}
	}
	if !oldest.IsZero() {
		p.Oldest = age(now.Sub(oldest))
	}
	for _, mail := range m.Inbox.Mail {
		p.MailUnread += mail.Unread
	}
	if m.Inbox.OldMail != nil {
		p.MailUnread += m.Inbox.OldMail.Unread
	}
	if m.TeamPage.Org != nil {
		p.TeamCount = len(m.TeamPage.Org.Teams)
	} else {
		for _, team := range m.TeamPage.Sessions {
			if !team.Closed {
				p.TeamCount++
			}
		}
	}
	for _, stage := range m.Flow {
		if stage.ID == StageInProgress {
			p.Progress = len(stage.CardIDs) + stage.Omitted
		}
	}
	p.NeedsLook = teamNeedsLookCount(m)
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
	return p
}

func buildInboxPage(inbox Inbox, now time.Time) pageInbox {
	p := pageInbox{Count: len(inbox.Items), Headline: "Nothing waits on you.", shown: map[string]bool{}}
	if inbox.ToolApprovalsUnavailable {
		p.GateWarning = toolApprovalsUnavailableNotice()
	}
	if inbox.DialogsUnavailable {
		p.DialogWarning = "Some agent dialogs could not be read. Healthy cards are shown; any missing prompt must be answered in its terminal."
	}
	blocking := 0
	for i, it := range inbox.Items {
		if it.Blocking {
			blocking++
		}
		item := newInboxTemplateItem(it, now, "", answerTextLimit())
		item.BeyondLimit = i >= viewLimit
		if i < viewLimit {
			p.shown[item.ID] = true
		}
		p.Items = append(p.Items, item)
	}
	if n := max(0, len(inbox.Items)-viewLimit); n > 0 {
		p.More = omittedLine(n, "item")
	}
	for _, it := range inbox.Answered {
		pa := pageAnswered{ID: inboxAnchor("answered/" + it.ID), Title: cleanTitle(it.Title), Answer: clean(it.Answer), From: clean(it.From), AnsweredAt: it.AnsweredAt.Format(time.RFC3339), AnsweredAge: age(now.Sub(it.AnsweredAt)) + " ago", Read: it.Read, SettledInChat: it.settledInChat}
		pa.ReadStatus = "delivered, not read yet"
		if it.ReadBy != "" {
			pa.ReadStatus = "read by " + clean(it.ReadBy)
			pa.ReadAt = it.ReadAt.Format(time.RFC3339)
			pa.ReadAge = age(now.Sub(it.ReadAt)) + " ago"
		}
		p.Answered = append(p.Answered, pa)
	}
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
	if n := len(inbox.Items); n > 0 {
		p.Headline = pluralize(n, "item") + map[bool]string{true: " waits", false: " wait"}[n == 1] + " on you"
		if blocking > 0 {
			p.Headline += ", " + strconv.Itoa(blocking) + map[bool]string{true: " blocks", false: " block"}[blocking == 1] + " work"
		}
		p.Headline += "."
	}
	for _, mail := range inbox.Mail {
		pm := pageMail{ID: inboxAnchor("mail/" + mail.Session), Session: clean(sessionLabel(mail.Session)), Counts: pluralize(mail.Unread, "unread message") + ", oldest " + age(seconds(mail.OldestAgeSeconds)), Read: mail.Read}
		p.Mail = append(p.Mail, pm)
	}
	if inbox.Older != nil {
		older := &pageOlderObligations{Window: formatConfiguredDuration(inbox.Older.Window), Total: inbox.Older.Total, Live: inbox.Older.Live, OffOrDormant: inbox.Older.OffOrDormant, Unknown: inbox.Older.Unknown, Agents: inbox.Older.Agents}
		for _, it := range inbox.Older.Owner {
			older.Owner = append(older.Owner, newInboxTemplateItem(it, now, "", answerTextLimit()))
		}
		p.Older = older
	}
	if inbox.OldMail != nil {
		om := &pageOldMail{
			Sessions: inbox.OldMail.Sessions,
			Unread:   inbox.OldMail.Unread,
			Oldest:   age(seconds(inbox.OldMail.OldestAgeSeconds)),
		}
		for _, mail := range inbox.OldMail.Rows {
			row := pageOldMailRow{Session: clean(sessionLabel(mail.Session)), Unread: mail.Unread, Oldest: age(seconds(mail.OldestAgeSeconds)), Read: mail.Read}
			om.Rows = append(om.Rows, row)
		}
		p.OldMail = om
	}
	p.MaxAge = formatConfiguredDuration(inbox.MaxAge)
	return p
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

// link supplies TeamOrg machine targets and htmlLink targets for Flow and
// notices: the item's row when shown, else the registered Inbox view ID.
func (p pageInbox) link(id string) string {
	if anchor := inboxAnchor(id); p.shown[anchor] {
		return anchor
	}
	return "view-inbox"
}

func inboxHTMLTarget(target string) string {
	if target == "view-inbox" {
		return "inbox"
	}
	return target
}

// htmlLink maps the machine fallback to the HTML route for Flow and notices.
func (p pageInbox) htmlLink(id string) string {
	return inboxHTMLTarget(p.link(id))
}

func buildInboxItem(it OwnerItem, now time.Time) pageInboxItem {
	pi := pageInboxItem{ID: inboxAnchor(it.ID), Summary: clean(it.Summary), LookFor: clean(it.LookFor), Effort: triageEffortWords(it.Effort), Links: it.Links, From: clean(it.From), Blocking: it.Blocking, IfLater: clean(it.IfLater), NoAnswer: clean(it.NoAnswer), Door: clean(it.Door), PermissionLearning: it.permissionLearning}
	if it.question != nil && it.Read != nil && !it.signoffUnavailable {
		pi.QuestionKey = it.ID
		pi.CheckThread = it.Read.Command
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
	pi.Kind = kindWord(clean(it.Kind), false)
	if it.toolApprovalID != "" {
		pi.GateKey = it.toolApprovalID
		pi.Kind = "tool approval"
		pi.GateExternal = it.ToolApproval != nil && it.ToolApproval.External
	}
	if it.dialog != nil {
		pi.DialogKey, pi.DialogDigest = it.ID, it.dialog.Digest
		pi.DialogTool, pi.DialogText = it.dialog.ApprovalTool, it.dialog.ApprovalText
		pi.DialogPermission, pi.DialogFreeText = it.dialog.Permission, it.dialog.FreeText
	}
	if it.Bead != "" {
		pi.Kind = "bead " + clean(it.Bead)
	}
	pi.Age = "age unknown"
	if !it.Since.IsZero() {
		pi.Age, pi.AgeAt = age(now.Sub(it.Since))+" ago", it.Since.Format(time.RFC3339)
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
	// The recommended option leads, then the others in the question's order.
	var ordered []OwnerOption
	for _, o := range it.Options {
		if o.Label == it.Recommended {
			ordered = append([]OwnerOption{o}, ordered...)
		} else {
			ordered = append(ordered, o)
		}
	}
	for i, o := range ordered {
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
		po := pageOption{DialogOption: dialogOption, DialogSignoff: signedDialog, Label: label, Effect: effect, Summary: clean(o.Summary), Recommended: o.Label == it.Recommended, Deny: effect != format.DecisionEffectAllow, PermissionWrite: it.permissionLearning && o.Label == permlearn.WriteDecisionLabel()}
		if po.Recommended {
			po.Why = clean(it.Why)
		}
		for _, s := range o.Pros {
			po.Pros = append(po.Pros, clean(s))
		}
		for _, s := range o.Cons {
			po.Cons = append(po.Cons, clean(s))
		}
		pi.Options = append(pi.Options, po)
	}
	for _, o := range ordered {
		if a, ok := answers["answer "+o.Label]; ok {
			pi.Buttons = append(pi.Buttons, pageButton{Label: "Copy answer: " + clean(o.Label), Command: a.Command})
			pi.Commands = append(pi.Commands, a)
		}
	}
	for _, a := range free {
		label := "Copy answer"
		if len(it.Options) > 0 {
			label = "Copy free answer"
		}
		pi.Buttons = append(pi.Buttons, pageButton{Label: actionButtonLabel(a, label), Command: a.Command})
		pi.Commands = append(pi.Commands, a)
	}
	pi.Commands = append(pi.Commands, acknowledge...)
	pi.Notes = it.Notes
	if it.Link != "" {
		pi.Link = it.Link
	}
	if it.Read != nil {
		if len(pi.Buttons) == 0 && pi.Link == "" {
			pi.Buttons = append(pi.Buttons, pageButton{Label: "Copy " + clean(it.Read.Label), Command: it.Read.Command})
		}
		pi.Commands = append(pi.Commands, *it.Read)
	}
	return pi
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
