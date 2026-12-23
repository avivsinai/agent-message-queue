package board

import (
	"cmp"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// OwnerItem is one thing that waits on the owner.
type OwnerItem struct {
	ruling     bool
	question   *QuestionPlan
	messageKey string // exact private selection key; never serialized
	// ToolApproval is private server-side routing for the owner resolver.
	// The browser receives only the request ID in the rendered control.
	toolApprovalID string
	ToolApproval   *InboxToolApproval  `json:"-"`
	Permission     *PermissionQuestion `json:"permission,omitempty"`
	// dialog is the private ordinary-dialog write route. dialogPromptID joins
	// the older terminal-only prompt card to its replacement.
	dialog         *InboxDialog
	dialogPromptID string
	ID             string        `json:"id"`   // the card or request it links to
	Kind           string        `json:"kind"` // question, permission, review_request, todo, bead, task
	Bead           string        `json:"bead,omitempty"`
	Title          string        `json:"title"`
	Summary        string        `json:"summary,omitempty"`
	LookFor        string        `json:"look_for,omitempty"`
	Effort         string        `json:"effort,omitempty"`
	Links          []format.Link `json:"links,omitempty"`
	From           string        `json:"from,omitempty"`
	Since          time.Time     `json:"since"`
	ReplyBy        *time.Time    `json:"reply_by,omitempty"`
	Blocking       bool          `json:"blocking"`
	// Door is the mark of a valid one-way-door decision on this item: the
	// go on a one-way door is an answer to the question, and the options
	// stay the answer. Empty for every two-way or unmarked item.
	Door        string           `json:"door,omitempty"`
	Options     []OwnerOption    `json:"options,omitempty"`
	Audit       *OwnerAuditBatch `json:"owner_audit,omitempty"`
	Recommended string           `json:"recommended,omitempty"`
	Why         string           `json:"why,omitempty"`
	IfLater     string           `json:"if_later,omitempty"`
	// Answer is one command per option (the option label is the body), then
	// the free-text answer and the acknowledgement.
	Answer []Action `json:"answer,omitempty"`
	// NoAnswer says why a request has no answer command.
	NoAnswer string  `json:"no_answer,omitempty"`
	Read     *Action `json:"read,omitempty"`
	// Link is the URL the owner acts through, set for a pull request that
	// asks for the owner's review.
	Link string `json:"link,omitempty"`
	// Notes carry facts the row's Details show as text, for example a pull
	// request address refused as a link because it is not https.
	Notes []Action `json:"notes,omitempty"`

	signoffUnavailable bool
	permissionLearning bool
	permissionRoot     string
}

// OwnerOption is one option of a decision.
type OwnerOption struct {
	Label   string   `json:"label"`
	Effect  string   `json:"effect,omitempty"`
	Summary string   `json:"summary,omitempty"`
	Pros    []string `json:"pros,omitempty"`
	Cons    []string `json:"cons,omitempty"`
}

// DecidedRecord is one decision an agent recorded and the owner can still
// overrule, inside the decided window. A record asks for nothing: it never
// counts as waiting.
type DecidedRecord struct {
	messageKey string    // exact private selection key; never serialized
	ID         string    `json:"id"`
	Title      string    `json:"title"`
	Summary    string    `json:"summary,omitempty"`
	From       string    `json:"from,omitempty"`
	Since      time.Time `json:"since"`
	Away       bool      `json:"away,omitempty"`

	Options []OwnerOption `json:"options,omitempty"`
	// Decided is the option taken; NotTaken holds the options the owner can
	// still choose instead.
	Decided  string   `json:"decided,omitempty"`
	NotTaken []string `json:"not_taken,omitempty"`
	Undo     string   `json:"undo,omitempty"`
	// TaskRef is the context.task_ref of the record, when it names one: the
	// task the decision is about, matched by exact equality.
	TaskRef string `json:"task_ref,omitempty"`
	// Replied marks a record the owner already answered: an owner reply whose
	// last ref names the record. It shows the reply in place of the overrule
	// control, because the decision is no longer open.
	replyKey   string
	Replied    string `json:"replied,omitempty"`
	RepliedAge string `json:"replied_age,omitempty"`
	// NoOverrule says why the row has no overrule command, in the same words
	// a question without an answer command gives its reason.
	NoOverrule string `json:"no_overrule,omitempty"`
	// Overrule is one reply per option not taken that reverses the decision;
	// it opens a todo the decider owes. Keeping the decision needs no action.
	Overrule []Action `json:"overrule,omitempty"`
	// OverrulePlan routes the served action into the mailbox that received
	// the record; it is never serialized with the board model.
	OverrulePlan *QuestionPlan `json:"-"`
	Read         *Action       `json:"read,omitempty"`
}

// AnsweredItem is one question the owner answered or settled in chat
// recently. It asks for nothing and is separate from the owner's waiting items.
type AnsweredItem struct {
	ID         string    `json:"id"`
	Title      string    `json:"title"`
	From       string    `json:"from,omitempty"`
	Answer     string    `json:"answer"`
	AnsweredAt time.Time `json:"answered_at"`
	ReadBy     string    `json:"read_by,omitempty"`
	ReadAt     time.Time `json:"read_at,omitzero"`
	Read       *Action   `json:"read,omitempty"`

	settledInChat bool
}

// OwnerMail is the owner's unread mail in one session. It is never an item.
type OwnerMail struct {
	Session          string  `json:"session"`
	Unread           int     `json:"unread"`
	OldestAgeSeconds float64 `json:"oldest_age_seconds"`
	Read             *Action `json:"read,omitempty"`
}

// OwnerOldMail is the unread mail older than the obligation age, folded to
// one line so old mail never shouts; Sessions keeps one row per old session
// with its read command, so nothing the open mail rows gave becomes
// unreachable.
type OwnerOldMail struct {
	Sessions          int         `json:"sessions"`
	Unread            int         `json:"unread"`
	OldestAgeSeconds  float64     `json:"oldest_age_seconds"`
	OldestSessionList string      `json:"oldest_sessions"`
	Rows              []OwnerMail `json:"rows,omitempty"`
}

// OlderObligations is a folded view of unresolved requests older than the
// configured reduction window. It is presentation only: these records never
// enter the current waiting count, Floor alerts, open work, or owed mail.
// Live means the station has a live wake; OffOrDormant includes unknown
// station evidence is accounted separately; neither state claims retirement.
type OlderObligations struct {
	Window       string       `json:"window"`
	Total        int          `json:"total"`
	Owner        []OwnerItem  `json:"owner,omitempty"`
	Live         int          `json:"live"`
	OffOrDormant int          `json:"off_or_dormant"`
	Unknown      int          `json:"unknown"`
	Agents       []OlderAgent `json:"agents,omitempty"`
}

// OlderAgent groups older unresolved obligations by the full participant
// identity, rather than by a bare handle shared across sessions or projects.
type OlderSeatState string

const (
	OlderSeatLive         OlderSeatState = "live"
	OlderSeatOffOrDormant OlderSeatState = "off_or_dormant"
	OlderSeatUnknown      OlderSeatState = "unknown"
)

type OlderAgent struct {
	Participant Participant    `json:"participant"`
	Count       int            `json:"count"`
	Live        bool           `json:"live"`
	State       OlderSeatState `json:"state"`
}

// Inbox is the owner's queue: items, blocking first, then oldest first; the
// decisions recorded without the owner inside the decided window, newest
// first; a closed group of recently answered questions with their receipt
// evidence; decisions taken without the owner; then mail lines, split at the
// obligation age into per-session rows and one folded line for older mail.
type Inbox struct {
	Items    []OwnerItem     `json:"items"`
	Answered []AnsweredItem  `json:"answered,omitempty"`
	Decided  []DecidedRecord `json:"decided,omitempty"`
	// DecidedWindow is the window the list was built with, so a face can
	// label it without reading the configuration.
	DecidedWindow time.Duration `json:"-"`
	AwayUntil     *time.Time    `json:"away_until,omitzero"`
	awayID        string
	Mail          []OwnerMail       `json:"mail,omitempty"`
	OldMail       *OwnerOldMail     `json:"old_mail,omitempty"`
	Older         *OlderObligations `json:"older_obligations,omitempty"`
	MaxAge        string            `json:"mail_max_age,omitempty"`
	// A companion read failure is not zero pending approvals and cannot be
	// turned into a claim that every known request is shown.
	ToolApprovalsUnavailable bool `json:"tool_approvals_unavailable,omitempty"`
	// DialogsUnavailable means at least one dialog source failed; healthy
	// sibling cards remain visible but the Inbox is not a complete reading.
	DialogsUnavailable bool `json:"dialogs_unavailable,omitempty"`
}

// buildInbox fills m.Inbox from the one rule of what waits on the owner: the
// cards in Needs you (including an unclaimed pull request whose open item
// waits on the human) and the open obligations owed by the owner handle. A
// question's options come from its opener's context.decision, parsed by the
// rule send applies; an invalid or absent decision gives a plain item.
// Decided records the messages that carry a taken option: a record asks for
// nothing, so it never counts as waiting. Answered questions are likewise
// closed history, not another obligation.
// PermissionLearningAnswerRefusal keeps ordinary board replies from
// suppressing a phone question. The separate permlearn.block action records
// board proof instead; write has its own passkey action and release gate.
func PermissionLearningAnswerRefusal(message Message) string {
	if slices.Contains(message.Labels, "permlearn") {
		return "Answer on the phone, or run `amq permissions decide <key> block` from the project to keep it blocked."
	}
	return ""
}

func ownerItemForAsk(s Snapshot, a Ask, sessionPaths map[string]string, peers map[string]bool, baseRoot string, identities projectIdentityCache) OwnerItem {
	message := s.messageEnvelope(a.Key)
	it := OwnerItem{ruling: a.Ruling, ID: a.Key, Kind: a.Kind, Title: a.Subject, Summary: s.messageSummary(a.Key), From: participantLabel(a.From), Since: a.Opened}
	// Triage is independent of the decision: an invalid stored block hides
	// only its facts, while the question and its answer remain available.
	if message.ContextError == "" {
		if triage, _, err := format.ParseTriage(message.Context); err == nil {
			it.LookFor, it.Effort, it.Links = triage.LookFor, triage.Effort, triage.Links
		}
	}
	if isOwnerAuditQuestion(message) {
		batch, authorized := s.authorizedOwnerAuditQuestion(message)
		var review *Message
		if authorized {
			review = s.reviewForAudit(batch)
		}
		switch {
		case !authorized:
			it.NoAnswer = "Only the session lead can open an owner review audit."
		case review == nil:
			it.NoAnswer = "The retained review is unavailable in this session."
		default:
			batch.review = review
			it.Audit = &batch
		}
	}
	if it.Title == "" {
		it.Title = a.Kind + " from " + it.From
	}
	if !a.ReplyBy.IsZero() {
		due := a.ReplyBy
		it.ReplyBy = &due
	}
	var labels []string
	if d, ok, why := readDecision(message); ok {
		if d.IsOneWayDoor() {
			it.Door = format.DoorOneWay
		}
		it.Blocking, it.Recommended, it.IfLater, it.Why = d.Blocking, d.Recommended, d.IfLater, d.Why
		for _, o := range d.Options {
			it.Options = append(it.Options, OwnerOption(o))
			labels = append(labels, o.Label)
		}
	} else if why != "" {
		it.NoAnswer = format.DecisionNotValidSentence(format.DecisionKey, why)
	}
	if refusal := PermissionLearningAnswerRefusal(message); refusal != "" {
		it.permissionLearning = true
		it.permissionRoot = message.Root
		it.Options = slices.DeleteFunc(it.Options, func(option OwnerOption) bool {
			return option.Label != permlearn.LabelBlock && option.Label != permlearn.DenyDecisionLabel() &&
				option.Label != permlearn.WriteDecisionLabel()
		})
		if len(it.Options) == 0 {
			it.NoAnswer = refusal
		}
	}
	notValid := it.NoAnswer != ""
	if a.answer != nil {
		root := sessionPaths[a.answer.OwnerSession]
		if root == "" && filepath.IsAbs(baseRoot) {
			root = filepath.Join(baseRoot, a.answer.OwnerSession)
		}
		if root == "" {
			for _, c := range message.Copies {
				if c.Session == a.Owner.Session && slices.Contains(c.Agents, reservedHuman) {
					root = c.Root
					break
				}
			}
		}
		if read, ok := ShowThread(root, a.answer.OwnerSession, a.answer.Thread); ok {
			it.Read = &read
		}
		// A not-valid decision block leaves no answer to click: the
		// owner reads the thread and answers there.
		if !notValid {
			it.Answer, it.question, it.NoAnswer = answerActionsCached(identities, a.answer, peers, root, labels...)
			if it.permissionLearning {
				it.Answer = nil
			}
			if a.Owner.Project != "" {
				it.question = nil
			}
		}
	}
	return it
}

func buildInbox(m *Model, s Snapshot, answerReceipts map[string]AnswerReceipt, sessionPaths map[string]string, peers map[string]bool, cfg Config, now time.Time, decidedWindow time.Duration, identities projectIdentityCache) {
	inbox := Inbox{Items: []OwnerItem{}}
	sessionRoot := func(session string) string {
		root := sessionPaths[session]
		if root == "" && filepath.IsAbs(m.BaseRoot) {
			root = filepath.Join(m.BaseRoot, session)
		}
		return root
	}
	messages := s.Messages
	seenTasks := m.SeenTasks
	if seenTasks == nil {
		seenTasks = map[string]bool{}
	}
	for _, col := range m.Columns {
		if col.ID != ColumnWaiting {
			continue
		}
		for _, c := range col.Cards {
			it := cardItem(c, peers, sessionPaths, seenTasks)
			if it.Kind != "hidden" {
				inbox.Items = append(inbox.Items, it)
			}
		}
	}
	for _, c := range m.Forge {
		if cardFlags(c) != nil {
			inbox.Items = append(inbox.Items, forgeItem(c))
		}
	}
	for _, a := range m.Asks {
		if !a.Human {
			continue
		}
		inbox.Items = append(inbox.Items, ownerItemForAsk(s, a, sessionPaths, peers, m.BaseRoot, identities))
	}
	// These rows come from obligations already retained by projectAsks.
	// Their Expired flag is a window fact, not settlement: closed records
	// stay closed and never acquire a new answer action.
	inbox.Older = olderObligations(s, m, sessionPaths, peers, cfg, identities)
	inbox.MaxAge = obligationMaxAgeString(cfg)
	for _, g := range m.Gates {
		mail := OwnerMail{Session: g.Session, Unread: g.OpenCount, OldestAgeSeconds: g.OldestAgeSeconds}
		if read, ok := ReadOwnerMail(sessionRoot(g.Session), g.Session, g.OpenCount); ok {
			mail.Read = &read
		}
		inbox.Mail = append(inbox.Mail, mail)
	}
	foldOldMail(&inbox, cfg)
	for _, rs := range m.Roster {
		for _, a := range rs.Agents {
			if d := dialogOwnerItem(sessionRoot(a.Session), a, now, cfg); d != nil {
				inbox.Items = append(inbox.Items, *d)
			}
		}
	}
	// One order rule for every item kind: blocking first, then oldest.
	sortOwnerItems(inbox.Items)
	inbox.Answered = answeredItems(messages, answerReceipts, now, identities)
	inbox.Answered = append(inbox.Answered, settledInChatItems(s, m.obligations, now, identities)...)
	slices.SortStableFunc(inbox.Answered, func(a, b AnsweredItem) int {
		return cmp.Or(b.AnsweredAt.Compare(a.AnsweredAt), cmp.Compare(a.ID, b.ID))
	})
	decided := s.decidedRecords(now, decidedWindow, peers, sessionPaths, identities)
	period, away := activeAwayPeriod(s.AwayPeriods, now)
	if away {
		until := period.end()
		inbox.AwayUntil = &until
		inbox.awayID = period.ID
	}
	for _, record := range decided {
		record.Away = !away && decisionDuringAway(record.Since, s.AwayPeriods)
		inbox.Decided = append(inbox.Decided, record)
	}
	inbox.DecidedWindow = decidedWindow
	m.Inbox = inbox
}

const answeredWindow = 12 * time.Hour

func answerText(answer Message) string {
	if _, ok, _ := readDecision(answer); ok {
		return strings.TrimSpace(answer.Body)
	}
	if text := firstLine(answer.Body); text != "" {
		return text
	}
	return "Decision taken; the original question holds its terms"
}

// answeredItems pairs recent owner answers with their original questions.
// Only the matching receipt in the asker's exact mailbox proves a read.
func answeredItems(messages map[string]Message, receipts map[string]AnswerReceipt, now time.Time, identities projectIdentityCache) []AnsweredItem {
	cutoff := now.Add(-answeredWindow)
	var out []AnsweredItem
	for key, answer := range messages {
		if answer.Kind != "answer" || answer.From != reservedHuman || len(answer.Refs) == 0 || len(answer.To) == 0 {
			continue
		}
		answeredAt, err := time.Parse(time.RFC3339Nano, answer.Created)
		if err != nil || answeredAt.Before(cutoff) || answeredAt.After(now) {
			continue
		}
		question, ok := messages[answer.Namespace+"#"+answer.Refs[len(answer.Refs)-1]]
		if !ok || question.Kind != "question" || !slices.Contains(question.To, reservedHuman) {
			continue
		}
		it := AnsweredItem{ID: key, Title: cleanTitle(question.Subject), From: question.From, Answer: answerText(answer), AnsweredAt: answeredAt}
		if it.Title == "" {
			it.Title = "Question answered"
		}
		if validThread(question.Thread) && !hasControl(question.Root) && !hasControl(question.Key) {
			read := newProjectActionCached(identities, question.Root, question.Session, "", "Read exact thread", "amq", "thread", "--id", question.Thread, "--include-body", "--json")
			it.Read = &read
		}
		if receipt, ok := receipts[answer.Key]; ok && receipt.Asker == answer.To[0] && !receipt.ReadAt.IsZero() && !receipt.ReadAt.Before(answeredAt) && !receipt.ReadAt.After(now) {
			it.ReadBy, it.ReadAt = receipt.Asker, receipt.ReadAt
		}
		out = append(out, it)
	}
	slices.SortStableFunc(out, func(a, b AnsweredItem) int {
		return cmp.Or(b.AnsweredAt.Compare(a.AnsweredAt), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// foldOldMail moves mail whose oldest message is past the obligation age (the
// same boundary as the ask cutoff; a zero age folds nothing) into one folded
// line, so old mail never shouts and nothing its rows gave is unreachable.
func foldOldMail(inbox *Inbox, cfg Config) {
	if len(inbox.Mail) == 0 {
		return
	}
	maxSeconds := cfg.obligationMaxAge().Seconds()
	var old []OwnerMail
	kept := inbox.Mail[:0]
	for _, mail := range inbox.Mail {
		if maxSeconds > 0 && mail.OldestAgeSeconds > maxSeconds {
			old = append(old, mail)
		} else {
			kept = append(kept, mail)
		}
	}
	inbox.Mail = kept
	if len(old) == 0 {
		return
	}
	om := OwnerOldMail{Rows: old}
	var names []string
	for _, mail := range old {
		om.Sessions++
		om.Unread += mail.Unread
		if mail.OldestAgeSeconds > om.OldestAgeSeconds {
			om.OldestAgeSeconds = mail.OldestAgeSeconds
			names = append([]string(nil), sessionLabel(mail.Session))
		} else if mail.OldestAgeSeconds == om.OldestAgeSeconds {
			names = append(names, sessionLabel(mail.Session))
		}
	}
	om.OldestSessionList = strings.Join(names, ", ")
	inbox.OldMail = &om
}

// readDecision is the one reader of a message's decision block, used by the
// item options, the decided rows, and the resolution of a submitted answer
// or overrule: a stale page cannot answer a message that is no longer
// valid. ok is false, and why names the reason in one short sentence, when
// the stored fact says the raw context repeated a key, the block does not
// parse, the task_ref is malformed, or the block disagrees with its
// message's envelope.
func readDecision(m Message) (d format.Decision, ok bool, why string) {
	if m.ContextError != "" {
		return format.Decision{}, false, "the message's context repeats the key " + m.ContextError
	}
	d, present, err := format.ParseDecision(m.Context)
	if err != nil {
		return format.Decision{}, false, err.Error()
	}
	if !present {
		return format.Decision{}, false, ""
	}
	if _, _, err := format.ParseTaskRef(m.Context); err != nil {
		return format.Decision{}, false, err.Error()
	}
	envelope := format.DecisionEnvelope{
		Kind:     m.Kind,
		Opens:    thread.OpensObligation(m.Kind, m.Labels),
		Priority: m.Priority,
		Notify:   m.Notify,
		Timers:   m.ReplyBy != "" || m.NewsBy != "",
	}
	if err := d.CheckEnvelope(envelope); err != nil {
		return format.Decision{}, false, err.Error()
	}
	return d, true, ""
}

// Decision envelope checks can need legacy timers and notification intent.
// Messages without a decision block can be classified from the record.
func (s Snapshot) messageDecision(key string) (format.Decision, bool, string) {
	m := s.Messages[key]
	if _, present := m.Context["decision"]; present {
		m = s.messageEnvelope(key)
	}
	return readDecision(m)
}

// decidedRecords collects the decision records inside the window, newest
// first. A record is a message of kind decision whose context.decision
// carries the option taken; an agent cannot decide a one-way door, so every
// record here names a two-way door or no door at all. The owner's own
// records and records between agents are not listed: only what an agent
// decided for the owner waits here. The overrule command replies with kind
// todo: the answer opens an obligation the decider owes.
func (s Snapshot) decidedRecords(now time.Time, window time.Duration, peers map[string]bool, sessionPaths map[string]string, identities projectIdentityCache) []DecidedRecord {
	if window <= 0 {
		return nil
	}
	var out []DecidedRecord
	messages := s.Messages
	replies := ownerReplyIndex(messages)
	for key, m := range messages {
		if m.Kind != format.KindDecision {
			continue
		}
		if m.From == reservedHuman || !slices.Contains(m.To, reservedHuman) {
			continue
		}
		created, err := time.Parse(time.RFC3339Nano, m.Created)
		if err != nil || pausedDeadline(created, created.Add(window), s.AwayPeriods).Before(now) {
			continue
		}
		d, ok, _ := s.messageDecision(key)
		if !ok || d.Decided == "" || d.IsOneWayDoor() {
			continue
		}
		rec := baseDecidedRecord(m, d, s.messageSummary(key), created)
		if reply, ok := latestOwnerReply(replies[m.ID]); ok {
			rec.replyKey = reply.Key
			rec.Replied, rec.RepliedAge = firstLine(reply.Body), age(now.Sub(mustTime(reply.Created, now)))
		} else {
			var reason string
			rec.Overrule, rec.OverrulePlan, reason = overruleActionsReasoned(m, rec.NotTaken, peers, sessionPaths, identities)
			rec.NoOverrule = reason
		}
		for _, a := range messageActionsCached(m, identities) {
			read := a
			rec.Read = &read
		}
		out = append(out, rec)
	}
	slices.SortStableFunc(out, func(a, b DecidedRecord) int {
		return cmp.Or(b.Since.Compare(a.Since), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// ownerReplyIndex indexes responses by direct parent only. reply copies
// earlier refs and appends the answered ID, so every earlier ref names context
// rather than the message the owner answered.
func ownerReplyIndex(messages map[string]Message) map[string][]Message {
	out := map[string][]Message{}
	for _, m := range messages {
		if m.From != reservedHuman || len(m.Refs) == 0 {
			continue
		}
		parent := m.Refs[len(m.Refs)-1]
		out[parent] = append(out[parent], m)
	}
	return out
}

// latestOwnerReply chooses the newest answer to a record's direct message ID.
// A later agent message never hides the owner's evidence.
func latestOwnerReply(replies []Message) (Message, bool) {
	var best Message
	found := false
	for _, m := range replies {
		if !found || m.Created > best.Created {
			best, found = m, true
		}
	}
	return best, found
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	const max = 80
	if r := []rune(s); len(r) > max {
		s = string(r[:max-1]) + "…"
	}
	return s
}

func mustTime(created string, now time.Time) time.Time {
	at, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return now
	}
	return at
}

// overruleActionsReasoned builds the replies that reverse a recorded
// decision: one routed reply per option not taken, through the one answer
// builder; a row without a command says why, the way a question without an
// answer command does.
func overruleActionsReasoned(m Message, notTaken []string, peers map[string]bool, sessionPaths map[string]string, identities projectIdentityCache) ([]Action, *QuestionPlan, string) {
	if len(notTaken) == 0 {
		return nil, nil, ""
	}
	if m.From == "" {
		return nil, nil, "the record's sender is unknown"
	}
	root := sessionPaths[m.Session]
	if root == "" {
		for _, c := range m.Copies {
			if c.Session == m.Session && slices.Contains(c.Agents, reservedHuman) {
				root = c.Root
				break
			}
		}
	}
	d := Destination{Handle: m.From, Session: m.Session, Project: m.FromProject}
	o := ObligationFacts{OpenerID: m.ID, Thread: m.Thread, OwnerSession: m.Session, Destination: &d}
	plan, reason := questionPlan(&o, peers, root)
	if reason != "" {
		return nil, nil, reason
	}
	out := make([]Action, 0, len(notTaken))
	for _, label := range notTaken {
		out = append(out, plan.copy(identities, "Copy overrule: "+label, format.KindTodo, "Overrule: choose "+label))
	}
	return out, &plan, ""
}

// dialogOwnerItem is one seat's waiting prompt as an owner item, blocking
// when the prompt is open past the dialog_wait setting (the one threshold
// the floor check shares): only a person at that terminal can answer it, so
// no answer command exists. An unconfirmed marker (older than the wake's
// quiet hold) reads "may still wait" and never blocks: the marker's age is
// not proof the prompt closed, and its item leaves at the same age at which
// an unanswered obligation leaves. A seat with no dialog object (an older
// amq binary) or with state none or not_assessed gives no item.
func dialogOwnerItem(sessionRoot string, a RosterAgent, now time.Time, cfg Config) *OwnerItem {
	d := a.Dialog
	if d == nil || (d.State != "open" && d.State != "unconfirmed") {
		return nil
	}
	since := time.Time{}
	if t, err := time.Parse(time.RFC3339, d.OpenedAt); err == nil {
		since = t
	}
	blocking := d.State == "open" && !since.IsZero() && now.Sub(since) > cfg.DialogWait
	if !since.IsZero() && now.Sub(since) <= cfg.DialogWait {
		// One threshold for both states on both faces: an item only past
		// dialog_wait, the same threshold the check problem uses. A fresh
		// unconfirmed marker may still wait, but it has not waited long
		// enough to earn the owner's Inbox.
		return nil
	}
	what := dialogguard.Bracket(d.What)
	unconfirmed := d.State == "unconfirmed"
	// An unconfirmed item is a may: it leaves the Inbox at the same age at
	// which an unanswered obligation leaves, and the Floor keeps the fact.
	if unconfirmed && !since.IsZero() && now.Sub(since) > cfg.obligationMaxAge() {
		return nil
	}
	title := a.Handle + " may still wait on a prompt"
	summary := "Its terminal may still show a prompt" + what + ". Only someone at that terminal can answer it; the marker's age is not proof it closed."
	if !unconfirmed {
		title = a.Handle + " waits on a prompt"
		summary = "Its terminal shows a permission prompt" + what + ". Only someone at that terminal can answer it."
	}
	it := OwnerItem{
		ID:             "dialog/" + a.Session + "/" + a.Handle,
		dialogPromptID: d.PromptID,
		Kind:           "prompt",
		Title:          title,
		Summary:        summary,
		From:           a.Session,
		Since:          since,
		Blocking:       blocking,
	}
	if check, ok := WakeCheck(sessionRoot, a.Session, a.Handle); ok {
		it.Read = &check
	}
	return &it
}

// obligationMaxAgeString is the mail split age as a duration string, for the
// JSON model and the page note; empty when expiry is disabled. It reads the
// one parser the ask cutoff uses (asks.go), so the two rules cannot differ.
func obligationMaxAgeString(cfg Config) string {
	d := cfg.obligationMaxAge()
	if d > 0 {
		return d.String()
	}
	return ""
}

// forgeItem is an unclaimed forge card flagged Needs you as an owner item: a
// pull request that asks for the owner's review is the owner's work even
// though no task claims it. Its title reads "Review #N: <the PR title>", its
// age starts at the pull request's opened time, and its link is the pull
// request's web URL, so the owner opens it in one step. A link that is not
// https is refused: the row then has no link and Details says why.
// pushedBy is the row words for who pushed a pull request card: "pushed
// from your account" for the viewer's own PR, "pushed by contributor" for an
// outside author, "" for an unknown login (// design row anatomy F1).
func pushedBy(c Card) string {
	for _, it := range c.Items {
		for _, e := range it.Evidence {
			if e.Field != "author" {
				continue
			}
			switch e.Value {
			case "your account":
				return "pushed from your account"
			case "contributor":
				return "pushed by contributor"
			}
		}
	}
	return ""
}

func forgeItem(c Card) OwnerItem {
	it := OwnerItem{ID: c.ID, Kind: "review_request", Title: c.Title, Summary: c.Summary, Since: c.OpenedAt}
	if it.Since.IsZero() {
		it.Since = c.Reason.Since
	}
	for _, ref := range c.Refs {
		if ref.Kind != RefForge {
			continue
		}
		if _, n, ok := strings.Cut(ref.ID, "#"); ok {
			it.Title = "Review #" + n + ": " + c.Title
		}
	}
	for _, i := range c.Items {
		for _, e := range i.Evidence {
			if e.Field == "type" && e.Value == ForgePullRequest && e.Text != "" {
				it.Title = "Review " + strings.TrimPrefix(e.Text, "PR ") + ": " + i.Title
			}
			// The author's words, one function for every face (ruling B).
			if e.Field == "author" && it.From == "" {
				it.From = pushedBy(c)
			}
			if e.Field == FieldSummary && it.Summary == "" {
				it.Summary = Sentence(e.Text)
			}
			if e.URL != "" && it.Link == "" {
				if u, err := url.Parse(e.URL); err == nil && u.Scheme == "https" {
					it.Link = e.URL
				} else {
					// The row says why there is no link; the raw address is
					// text in Details, never a link.
					it.NoAnswer = "No link: the pull request address is not https."
					it.Notes = append(it.Notes, Action{Label: "pull request address", Command: e.URL})
				}
			}
		}
	}
	return it
}

// cardItem is a Needs you card as an owner item: a decision task with no
// question that names it says the options have not been sent; a bead shows
// its show-bead command; an obligation card answers through AnswerActions.
func cardItem(c Card, peers map[string]bool, sessionPaths map[string]string, seenTasks map[string]bool) OwnerItem {
	it := OwnerItem{ID: c.ID, Kind: "task", Title: c.Title, Summary: c.Summary, Since: c.Reason.Since, Door: cardDoor(c)}
	if c.Requester != nil {
		it.From = ownerLabel(*c.Requester, nil)
	} else if pushed := pushedBy(c); pushed != "" {
		// An unclaimed pull request names who pushed it (ruling B).
		it.From = pushed
	}
	for _, ref := range c.Refs {
		if ref.Kind == RefBead {
			it.Kind, it.Bead = "bead", ref.ID
			break
		}
	}
	if decisionJoined(c, seenTasks) || doorJoined(c, seenTasks) {
		// A question with context.task_ref names this task; the question's row
		// carries the decision or the one-way door's go, so the task folds
		// into it.
		it.Kind = "hidden"
		return it
	}
	if isDecisionItem(c) {
		// The row keeps its kind and its show command: the facts are the
		// added fields, not a new kind. No answer button — the options have
		// not been sent yet.
		it.Summary = "The options have not been sent yet."
		it.NoAnswer = "no question carries this decision's options"
		for _, a := range c.Actions {
			if a.Label == "show bead" || a.Label == "show thread" {
				read := a
				it.Read = &read
				break
			}
		}
		return it
	}
	for _, i := range c.Items {
		if i.Obligation == nil {
			continue
		}
		for _, e := range i.Evidence {
			if e.Field == "kind" && e.Value != "" {
				it.Kind = e.Value
				break
			}
		}
		it.Answer, _, it.NoAnswer = AnswerActions(i.Obligation, peers, sessionPaths[i.Obligation.OwnerSession])
		break
	}
	for _, a := range c.Actions {
		if a.Label == "show bead" || a.Label == "show thread" {
			read := a
			it.Read = &read
			break
		}
	}
	return it
}

// seenTaskRefs collects the task references the open asks name in
// context.task_ref: a task folds only into a question that is itself an
// Inbox row, so the record is read from the asks the obligation rule kept
// open, never from all messages. An answered or expired question folds
// nothing. The map holds the reference strings verbatim; the fold matches
// them by exact equality against the task a card stands for.
func seenTaskRefs(asks []Ask) map[string]bool {
	seen := map[string]bool{}
	for _, a := range asks {
		if !a.Human || a.Kind != "question" {
			continue
		}
		if a.question != nil {
			if ref, ok := questionTaskRef(*a.question); ok {
				seen[ref] = true
			}
		}
	}
	return seen
}

// questionTaskRef reads context.task_ref of a question through
// format.ParseTaskRef, the one shape rule. The value is matched by exact
// equality against the ids of the tasks the snapshot really has; a
// syntactic check alone never joins a task. A message whose context is
// ambiguous (context_error set) joins nothing: its task_ref was read from
// a decode that folded a repeated key.
func questionTaskRef(m Message) (string, bool) {
	if m.ContextError != "" {
		return "", false
	}
	ref, _, err := format.ParseTaskRef(m.Context)
	if err != nil || ref == "" {
		return "", false
	}
	return ref, true
}

// doorJoined folds a one-way-door task into the question that names it:
// the go is an answer to that question, so the task's own row must not
// offer a second way to give it.
func doorJoined(c Card, seenTasks map[string]bool) bool {
	return cardDoor(c) == DoorOneWay && seenTasks[cardTaskRef(c)]
}

// isDecisionItem says whether a Needs you card is a decision the owner must
// make with no question that carries its options: the tracker records the
// item as a decision that waits on the human.
func isDecisionItem(c Card) bool {
	for _, i := range c.Items {
		if i.State == StateNeedsHuman && evidenceValue(i, "issue_type") == "decision" {
			return true
		}
	}
	return false
}

// decisionJoined says an open question with context.task_ref names the task,
// so the question's row carries the decision. The reference matches by exact
// equality against the ids of the tasks the snapshot really has; a task that
// only looks named keeps its row.
func decisionJoined(c Card, seenTasks map[string]bool) bool {
	return cardTaskRef(c) != "" && seenTasks[cardTaskRef(c)]
}

// decisionNeedsOptions is the one predicate for "this decision task is named
// by an open question". buildInbox folds the task into the question's row;
// Check does not raise decision_without_options for it.
func decisionNeedsOptions(c Card, seenTasks map[string]bool) bool {
	return isDecisionItem(c) && !seenTasks[cardTaskRef(c)]
}

// cardTaskRefs lists the task ids a card stands for: its tracker task ids
// and its bead refs. A question's context.task_ref folds the card only by
// exact equality with one of these.
func cardTaskRefs(c Card) []string {
	refs := []string{}
	for _, ref := range c.Refs {
		if ref.Kind == RefBead {
			refs = append(refs, ref.ID)
		}
	}
	return refs
}

// cardTaskRef is the one task reference a card stands for, or "".
func cardTaskRef(c Card) string {
	refs := cardTaskRefs(c)
	if len(refs) == 0 {
		return ""
	}
	return refs[0]
}

// obligationAnswer is the answer route of an obligation the snapshot's
// thread reduction holds open, by the rules thread open reports.
func obligationAnswer(ob *thread.Obligation) *ObligationFacts {
	kind, labels := thread.ClosingReply(ob.Opener.Kind)
	facts := &ObligationFacts{OpenerID: ob.Opener.ID, Thread: ob.Opener.Thread, OwnerSession: ob.Owner.Session, CompletionKind: kind, CompletionLabels: labels, AcknowledgeKind: format.KindStatus}
	if d, err := thread.ReplyDestination(ob); err == nil {
		facts.Destination = &Destination{Handle: d.Handle, Session: d.Session, Project: d.Project}
	}
	return facts
}

// decidedWindow is the board's decided_window, with the default when the
// configuration names none or names a non-positive duration (which parse
// refuses with a warning, leaving the default in place).
func decidedWindow(cfg Config) time.Duration {
	if cfg.DecidedWindow > 0 {
		return cfg.DecidedWindow
	}
	return DefaultConfig().DecidedWindow
}

// decidedWindowFor reads the window the list was built with, formatted for
// people; the model stores the duration the list was built with.
func decidedWindowFor(inbox Inbox) string {
	w := inbox.DecidedWindow
	if w <= 0 {
		w = DefaultConfig().DecidedWindow
	}
	return windowForPeople(w)
}
