package board

import (
	"cmp"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// OwnerItem is one thing that waits on the owner.
type OwnerItem struct {
	ruling      bool
	question    *QuestionPlan
	ID          string        `json:"id"`   // the card or request it links to
	Kind        string        `json:"kind"` // question, review_request, todo, bead, task
	Bead        string        `json:"bead,omitempty"`
	Title       string        `json:"title"`
	Summary     string        `json:"summary,omitempty"`
	From        string        `json:"from,omitempty"`
	Since       time.Time     `json:"since"`
	ReplyBy     *time.Time    `json:"reply_by,omitempty"`
	Blocking    bool          `json:"blocking"`
	Options     []OwnerOption `json:"options,omitempty"`
	Recommended string        `json:"recommended,omitempty"`
	IfLater     string        `json:"if_later,omitempty"`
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
}

// OwnerOption is one option of a decision.
type OwnerOption struct {
	Label   string   `json:"label"`
	Summary string   `json:"summary,omitempty"`
	Pros    []string `json:"pros,omitempty"`
	Cons    []string `json:"cons,omitempty"`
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

// Inbox is the owner's queue: items, blocking first, then oldest first; then
// the mail lines, split at the obligation age into per-session rows and one
// folded line for older mail.
type Inbox struct {
	Items   []OwnerItem   `json:"items"`
	Mail    []OwnerMail   `json:"mail,omitempty"`
	OldMail *OwnerOldMail `json:"old_mail,omitempty"`
	MaxAge  string        `json:"mail_max_age,omitempty"`
}

// buildInbox fills m.Inbox from the one rule of what waits on the owner: the
// cards in Needs you (including an unclaimed pull request whose open item
// waits on the human) and the open obligations owed by the owner handle. A
// question's options come from its opener's context.decision, parsed by the
// rule send applies; an invalid or absent decision gives a plain item.
func buildInbox(m *Model, messages map[string]Message, sessionPaths map[string]string, peers map[string]bool, cfg Config) {
	inbox := Inbox{Items: []OwnerItem{}}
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
		message := messages[a.Key]
		it := OwnerItem{ruling: a.Ruling, ID: a.Key, Kind: a.Kind, Title: a.Subject, Summary: Sentence(message.Body), From: participantLabel(a.From), Since: a.Opened}
		if it.Title == "" {
			it.Title = a.Kind + " from " + it.From
		}
		if !a.ReplyBy.IsZero() {
			due := a.ReplyBy
			it.ReplyBy = &due
		}
		var labels []string
		if d, ok, err := format.ParseDecision(message.Context); ok && err == nil {
			it.Blocking, it.Recommended, it.IfLater = d.Blocking, d.Recommended, d.IfLater
			for _, o := range d.Options {
				it.Options = append(it.Options, OwnerOption(o))
				labels = append(labels, o.Label)
			}
		}
		if a.answer != nil {
			root := sessionPaths[a.answer.OwnerSession]
			if root == "" {
				for _, c := range message.Copies {
					if c.Session == a.Owner.Session && slices.Contains(c.Agents, reservedHuman) {
						root = c.Root
						break
					}
				}
			}
			it.Answer, it.question, it.NoAnswer = AnswerActions(a.answer, peers, root, labels...)
			if a.Owner.Project != "" {
				it.question = nil
			}
			if read, ok := ShowThread(root, a.answer.Thread); ok {
				it.Read = &read
			}
		}
		inbox.Items = append(inbox.Items, it)
	}
	inbox.MaxAge = obligationMaxAgeString(cfg)
	for _, g := range m.Gates {
		mail := OwnerMail{Session: g.Session, Unread: g.OpenCount, OldestAgeSeconds: g.OldestAgeSeconds}
		if read, ok := ReadOwnerMail(g.Session, g.OpenCount); ok {
			mail.Read = &read
		}
		inbox.Mail = append(inbox.Mail, mail)
	}
	if len(inbox.Mail) > 0 {
		// The same boundary as the ask cutoff: mail whose oldest message is
		// past the obligation age folds (a zero age folds nothing).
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
		if len(old) > 0 {
			om := OwnerOldMail{Rows: old}
			var names []string
			for _, mail := range old {
				om.Sessions++
				om.Unread += mail.Unread
				if mail.OldestAgeSeconds > om.OldestAgeSeconds {
					om.OldestAgeSeconds = mail.OldestAgeSeconds
					names = append([]string(nil), mail.Session)
				} else if mail.OldestAgeSeconds == om.OldestAgeSeconds {
					names = append(names, mail.Session)
				}
			}
			om.OldestSessionList = strings.Join(names, ", ")
			inbox.OldMail = &om
		}
	}
	for _, rs := range m.Roster {
		for _, a := range rs.Agents {
			if d := dialogOwnerItem(a, m.GeneratedAt, cfg); d != nil {
				inbox.Items = append(inbox.Items, *d)
			}
		}
	}
	// One order rule for every item kind: blocking first, then oldest.
	slices.SortStableFunc(inbox.Items, func(a, b OwnerItem) int {
		if a.Blocking != b.Blocking {
			if a.Blocking {
				return -1
			}
			return 1
		}
		return cmp.Or(a.Since.Compare(b.Since), cmp.Compare(a.ID, b.ID))
	})
	m.Inbox = inbox
}

// dialogOwnerItem is one seat's waiting prompt as an owner item, blocking
// when the prompt is open past the dialog_wait setting (the one threshold
// the floor check shares): only a person at that terminal can answer it, so
// no answer command exists. An unconfirmed marker (older than the wake's
// quiet hold) reads "may still wait" and never blocks: the marker's age is
// not proof the prompt closed, and its item leaves at the same age at which
// an unanswered obligation leaves. A seat with no dialog object (an older
// amq binary) or with state none or not_assessed gives no item.
func dialogOwnerItem(a RosterAgent, now time.Time, cfg Config) *OwnerItem {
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
		ID:       "dialog/" + a.Session + "/" + a.Handle,
		Kind:     "prompt",
		Title:    title,
		Summary:  summary,
		From:     a.Session,
		Since:    since,
		Blocking: blocking,
	}
	if check, ok := WakeCheck(a.Session, a.Handle); ok {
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
	it := OwnerItem{ID: c.ID, Kind: "task", Title: c.Title, Summary: c.Summary, Since: c.Reason.Since}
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
	if decisionJoined(c, seenTasks) {
		// A question with context.task_ref names this task; the question's row
		// carries the decision, so the task folds into it.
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

// validTaskRef says whether the string can be a context.task_ref value:
// 1 to 64 Unicode code points, no whitespace, control or bidi format
// characters (bead x36b.2's contract read; format.ParseTaskRef owns the
// shared form once x36b.2 merges).
func validTaskRef(ref string) bool {
	if ref == "" || len([]rune(ref)) > 64 {
		return false
	}
	for _, r := range ref {
		if r <= 0x20 || r == 0x7f || (r >= 0x200b && r <= 0x200f) || r == 0x2028 || r == 0x2029 ||
			r == 0x2066 || r == 0x202a || r == 0x202c || (r >= 0x2066 && r <= 0x2069) || r == 0xfeff {
			return false
		}
	}
	return true
}

// questionTaskRef reads context.task_ref of a question: the opaque task: the opaque task
// reference the question names, when it names one. The value is matched by
// exact equality against the ids of the tasks the snapshot really has; a
// syntactic check alone never joins a task (bead x36b.2's contract read).
// format.ParseTaskRef replaces this local read when x36b.2 merges.
func questionTaskRef(m Message) (string, bool) {
	ref, ok := m.Context["task_ref"].(string)
	if !ok || !validTaskRef(ref) {
		return "", false
	}
	return ref, true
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
