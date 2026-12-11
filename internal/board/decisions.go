package board

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

const (
	decisionsViewLimit = 50
	decisionTextRunes  = 280
)

const (
	DecisionWithout      = "decided_without_owner"
	DecisionOverruled    = "overruled"
	DecisionOwnerAnswer  = "answered_by_owner"
	DecisionByOwner      = "decided_by_owner"
	overruleChoicePrefix = "Overrule: choose "
)

// DecisionRecord is the retained history behind a read-only Decisions row.
// Only IDs and fields intended for view_decision are serialized.
type DecisionRecord struct {
	DecidedRecord
	MessageID   string
	Subject     string
	Text        string
	Door        string
	State       string
	Created     string
	Refs        []string
	AnsweredAt  string
	InboxAnchor string
}

// DecisionView keeps the complete count separate from the bounded records.
type DecisionView struct {
	Total   int              `json:"total"`
	Records []DecisionRecord `json:"records"`
}

func baseDecidedRecord(m Message, d format.Decision, summary string, created time.Time) DecidedRecord {
	rec := DecidedRecord{
		ID: m.Key, Title: m.Subject, Summary: summary, Since: created,
		Decided: d.Decided, Undo: d.Undo,
	}
	if ref, ok, _ := format.ParseTaskRef(m.Context); ok {
		rec.TaskRef = ref
	}
	if rec.Title == "" {
		rec.Title = "decision by " + m.From
	}
	if m.From != "" && !hasControl(m.From) {
		rec.From = m.From
	}
	for _, option := range d.Options {
		rec.Options = append(rec.Options, OwnerOption(option))
		if option.Label != d.Decided {
			rec.NotTaken = append(rec.NotTaken, option.Label)
		}
	}
	return rec
}

// isDecisionHistory separates recorded choices from the independent
// standing-orders view, which owns its authorizing and withdrawal labels.
func isDecisionHistory(m Message) bool {
	return m.Kind == format.KindDecision && !slices.Contains(m.Labels, StandingOrderLabel) && !slices.Contains(m.Labels, WithdrawOrderLabel)
}

// FillDecisions projects decision history, not only the Inbox's
// agent-to-owner, two-way, time-bounded overrule records. Parsing observes
// immutable context; it does not turn an old invalid record into an answer.
func (s Snapshot) FillDecisions(m *Model) error {
	m.labelKey = s.labelKey
	defer publicMessageReferences(m)
	anchors := map[string]string{}
	for _, item := range m.Inbox.Decided {
		id := publicMessageKey(item.ID, s.labelKey)
		anchors[id] = inboxAnchor("decided/" + id)
	}
	type datedDecision struct {
		message  Message
		decision format.Decision
		at       time.Time
	}
	// Include orders in the reference index so their inherited-kind replies
	// are recognized even though Orders owns the displayed records.
	decisionIDs := make(map[string]bool)
	for _, msg := range s.Messages {
		if msg.Kind == format.KindDecision {
			decisionIDs[msg.ID] = true
			decisionIDs[msg.Key] = true
			decisionIDs[msg.Namespace+"#"+msg.ID] = true
		}
	}
	all := make([]datedDecision, 0)
	for _, msg := range s.Messages {
		if !isDecisionHistory(msg) {
			continue
		}
		// A normal reply keeps the parent's kind but not its decision context.
		// Its last ref identifies the decision rather than a new one.
		if msg.Context[format.DecisionKey] == nil && len(msg.Refs) > 0 && decisionIDs[msg.Refs[len(msg.Refs)-1]] {
			continue
		}
		created, err := time.Parse(time.RFC3339Nano, msg.Created)
		if err != nil {
			created = time.Time{}
		}
		all = append(all, datedDecision{message: msg, decision: decisionMetadata(msg), at: created})
	}
	slices.SortStableFunc(all, func(a, b datedDecision) int {
		return cmp.Or(b.at.Compare(a.at), cmp.Compare(a.message.Key, b.message.Key))
	})
	replies := ownerReplyIndex(s.Messages)
	rows := make([]DecisionRecord, 0, min(len(all), decisionsViewLimit))
	for i, item := range all {
		if i == decisionsViewLimit {
			break
		}
		msg, decision := item.message, item.decision
		// Only displayed records need body extraction and verification.
		summary := s.messageSummary(msg.Key)
		text := decision.Decided
		if text == "" {
			text = summary
		}
		state, answeredAt := s.decisionResolution(replies, msg)
		row := DecisionRecord{
			DecidedRecord: baseDecidedRecord(msg, decision, summary, item.at),
			MessageID:     msg.ID, Subject: msg.Subject, Text: text, Door: decision.Door, State: state,
			Created: msg.Created, Refs: append([]string{}, msg.Refs...), AnsweredAt: answeredAt,
		}
		row.InboxAnchor = anchors[publicMessageKey(msg.Key, s.labelKey)]
		rows = append(rows, row)
	}
	m.Decisions = DecisionView{Total: len(all), Records: rows}
	return s.EvidenceError()
}

// A history row retains its recorded choice and door even when its old
// context no longer passes action validation. No raw field can become an
// Inbox or served answer through this read-only view.
func decisionMetadata(msg Message) format.Decision {
	decision, _, err := format.ParseDecision(msg.Context)
	if err == nil {
		return decision
	}
	raw, _ := msg.Context[format.DecisionKey].(map[string]any)
	chosen, _ := raw["decided"].(string)
	door, _ := raw["door"].(string)
	if door != format.DoorOneWay && door != format.DoorTwoWay {
		door = ""
	}
	return format.Decision{Decided: chosen, Door: door}
}

// decisionResolution uses the shared direct-parent replies index. An ordinary
// owner todo is not an overrule: the existing action has this exact body shape.
func (s Snapshot) decisionResolution(replies map[string][]Message, record Message) (state, answerAt string) {
	if record.From == reservedHuman {
		return DecisionByOwner, ""
	}
	overruled := false
	for _, candidate := range replies[record.ID] {
		if candidate.Kind == format.KindTodo && strings.HasPrefix(strings.TrimSpace(s.verifiedMessage(candidate.Key).Body), overruleChoicePrefix) {
			overruled = true
			break
		}
	}
	if reply, answered := latestOwnerReply(replies[record.ID]); answered {
		if overruled {
			return DecisionOverruled, reply.Created
		}
		return DecisionOwnerAnswer, reply.Created
	}
	return DecisionWithout, ""
}

func (r DecisionRecord) FullText() string {
	return clean(strings.TrimSpace(r.Text))
}

func (r DecisionRecord) Excerpt() string {
	runes := []rune(r.FullText())
	if len(runes) <= decisionTextRunes {
		return string(runes)
	}
	return string(runes[:decisionTextRunes-1]) + "…"
}

func (r DecisionRecord) StateLabel() string {
	return strings.ReplaceAll(r.State, "_", " ")
}

func (r DecisionRecord) DoorLabel() string {
	return strings.ReplaceAll(r.Door, "_", "-")
}

type pageDecisions struct {
	Total   int
	Records []pageDecision
}

type pageDecision struct {
	DecisionRecord
	Title, TimeLabel, ResponseTime string
}

func buildDecisionsPage(m Model) pageDecisions {
	rows := make([]pageDecision, 0, len(m.Decisions.Records))
	for _, row := range m.Decisions.Records {
		page := pageDecision{DecisionRecord: row, Title: cleanTitle(row.Title), TimeLabel: decisionClock(row.Since, m.GeneratedAt)}
		if at, err := time.Parse(time.RFC3339Nano, row.AnsweredAt); err == nil {
			page.ResponseTime = decisionClock(at, m.GeneratedAt)
		}
		rows = append(rows, page)
	}
	return pageDecisions{Total: m.Decisions.Total, Records: rows}
}

func decisionClock(at, now time.Time) string {
	if at.IsZero() || now.IsZero() {
		return ""
	}
	return clockWords(at) + " · " + age(now.Sub(at)) + " ago"
}

func writeDecisions(b *strings.Builder, m Model) {
	view := m.Decisions
	fmt.Fprintf(b, "\n== Decisions ==\n%d recorded; newest %d\n", view.Total, len(view.Records))
	for _, row := range view.Records {
		parts := []string{clean(row.StateLabel())}
		if row.Door != "" {
			parts = append(parts, clean(row.DoorLabel()))
		}
		parts = append(parts, clean(row.From))
		fmt.Fprintln(b, "  "+strings.Join(parts, " · "))
		fmt.Fprintf(b, "    %s: %s\n", cleanTitle(row.Title), clean(row.Excerpt()))
		refs := strings.Join(row.Refs, ", ")
		if refs == "" {
			refs = "none"
		}
		fmt.Fprintf(b, "    time: %s; refs: %s\n", clean(decisionClock(row.Since, m.GeneratedAt)), clean(refs))
		if at, err := time.Parse(time.RFC3339Nano, row.AnsweredAt); err == nil {
			fmt.Fprintf(b, "    owner response: %s\n", clean(decisionClock(at, m.GeneratedAt)))
		}
		if row.Excerpt() != row.FullText() {
			fmt.Fprintln(b, "    full chosen text: amq-board --view decisions --json")
		}
		if row.InboxAnchor != "" {
			fmt.Fprintln(b, "    existing decision or overrule: amq-board --view inbox")
		}
	}
	if omitted := view.Total - len(view.Records); omitted > 0 {
		fmt.Fprintf(b, "  %d older decisions omitted by the %d-record cap\n", omitted, decisionsViewLimit)
	}
}
