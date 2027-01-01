package board

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	ownerInstructionOverdueAfter = 24 * time.Hour
	OwnerUnrecordedAfter         = 15 * time.Minute
)

func IsInstructionAction(action string) bool {
	return action == ActionInstructionDone || action == ActionInstructionDrop || action == ActionInstructionAgain
}

func ValidateInstructionAction(q AnswerRequest) bool {
	if !IsInstructionAction(q.Action) || !validOwnerActionID(q.ActionID) {
		return false
	}
	itemNamespace, _, itemErr := instruction.ParseID(q.Item)
	expectNamespace, _, expectErr := instruction.ParseID(q.Expect)
	return itemErr == nil && expectErr == nil && itemNamespace == "" && expectNamespace == "" &&
		q.Option == "" && q.Text == "" && q.Session == "" && q.Handle == "" && q.Kind == "" && q.Generation == "" &&
		q.Model == "" && q.CurrentModel == "" && q.Reason == "" && q.Disposition == "" && q.PR == "" &&
		q.AudienceRole == "" && q.AudienceSession == "" && len(q.Context) == 0 && len(q.Labels) == 0 && q.Payload == ""
}

// HasInstructionLifecycle reports whether the held publication contains an
// action that can make an owner instruction visible. Captures alone cannot.
func (s Snapshot) HasInstructionLifecycle(ctx context.Context) bool {
	found := false
	s.HistoryRange(func(message Message) bool {
		if message.Thread != instruction.CaptureThread || message.Kind != format.KindEvent {
			return true
		}
		if message.Context == nil {
			full, err := loadHistoryEnvelope(ctx, s, message.Key)
			if err != nil {
				found = true // Fail toward the child, which reports the precise read error.
				return false
			}
			message = full
		}
		if hasInstructionLifecycle(message) {
			found = true
			return false
		}
		return true
	})
	return found
}

func hasInstructionLifecycle(message Message) bool {
	_, found := message.Context[instruction.LifecycleContext]
	_, imported := message.Context[instruction.ImportContext]
	return found || imported
}

func HasInstructionLifecycleMessages(messages []Message) bool {
	for _, message := range messages {
		if hasInstructionLifecycle(message) {
			return true
		}
	}
	return false
}

// HasUnrecordedCaptureMessages reports base-root captures that no lifecycle
// action references. Recent captures are included so one read can memo their times.
func HasUnrecordedCaptureMessages(messages []Message, baseRoot string) bool {
	linked := map[string]bool{}
	for _, message := range messages {
		if hasInstructionLifecycle(message) {
			for _, ref := range message.Refs {
				linked[ref] = true
			}
		}
	}
	for _, message := range messages {
		if message.Root != baseRoot || message.Thread != instruction.CaptureThread || message.Kind != format.KindEvent ||
			message.From != thread.HumanHandle || hasInstructionLifecycle(message) || linked[message.ID] {
			continue
		}
		return true
	}
	return false
}

// HasUnrecordedCapture also reports whether every required capture envelope
// was readable. An unreadable body must not become a successful zero.
func (s Snapshot) HasUnrecordedCapture(ctx context.Context) (hasCapture, evidenceRead bool) {
	var messages []Message
	evidenceRead = true
	s.HistoryRange(func(message Message) bool {
		if message.Root != s.BaseRoot || message.Thread != instruction.CaptureThread {
			return true
		}
		if message.Context == nil {
			full, err := loadHistoryEnvelope(ctx, s, message.Key)
			if err != nil {
				evidenceRead = false
				return false
			}
			message = full
		}
		messages = append(messages, message)
		return true
	})
	if !evidenceRead {
		return false, false
	}
	return HasUnrecordedCaptureMessages(messages, s.BaseRoot), true
}

// HasInstructionCaptureMessages reports new or changed base-root capture and
// lifecycle rows. Any such row invalidates the memoized unrecorded result.
func HasInstructionCaptureMessages(messages []Message, baseRoot string) bool {
	for _, message := range messages {
		if message.Root == baseRoot && message.Thread == instruction.CaptureThread && message.Kind == format.KindEvent {
			return true
		}
	}
	return false
}

// OwnerCapture retains only a verified capture's creation time.
type OwnerCapture struct {
	Created string `json:"created"`
}

// OwnerUnrecordedSummary is the owner-only view of verified base-root captures.
// A failed read has a null count, never a zero that looks complete.
type OwnerUnrecordedSummary struct {
	Read             bool     `json:"read"`
	Status           string   `json:"status"`
	Count            *int     `json:"count"`
	OldestAgeSeconds *float64 `json:"oldest_age_seconds"`
	Scope            string   `json:"scope"`
}

func ownerUnrecordedSummary(m Model) OwnerUnrecordedSummary {
	summary := OwnerUnrecordedSummary{Read: m.UnrecordedRead, Status: "not read", Scope: "base_root"}
	if !m.UnrecordedRead {
		return summary
	}
	summary.Status = "read"
	count := 0
	var oldest time.Duration
	for _, capture := range m.Unrecorded {
		created, err := time.Parse(time.RFC3339Nano, capture.Created)
		if err != nil {
			continue
		}
		age := m.GeneratedAt.Sub(created)
		if age < OwnerUnrecordedAfter {
			continue
		}
		count++
		if age > oldest {
			oldest = age
		}
	}
	summary.Count = &count
	if count > 0 {
		oldestAgeSeconds := oldest.Round(time.Second).Seconds()
		summary.OldestAgeSeconds = &oldestAgeSeconds
	}
	return summary
}

func ownerUnrecordedText(summary OwnerUnrecordedSummary) string {
	if !summary.Read || summary.Count == nil {
		return "Owner messages not recorded: not read; base root only."
	}
	if *summary.Count == 0 {
		return "0 owner messages not recorded; base root only."
	}
	noun := "messages"
	if *summary.Count == 1 {
		noun = "message"
	}
	text := fmt.Sprintf("%d owner %s not recorded", *summary.Count, noun)
	if summary.OldestAgeSeconds != nil {
		oldest := time.Duration(*summary.OldestAgeSeconds * float64(time.Second))
		text += "; oldest " + oldest.String()
	}
	return text + "; base root only."
}

// OwnerInstruction is the public, read-only lifecycle of one promoted owner record.
type OwnerInstruction struct {
	Root        string                         `json:"-"`
	ID          string                         `json:"id"`
	Type        string                         `json:"type"`
	State       string                         `json:"state"`
	Created     string                         `json:"created"`
	SourceSeat  string                         `json:"source_seat,omitempty"`
	PromotedBy  string                         `json:"promoted_by,omitempty"`
	PromotionID string                         `json:"promotion_id,omitempty"`
	CurrentID   string                         `json:"current_id,omitempty"`
	AcceptedID  string                         `json:"accepted_id,omitempty"`
	PromotedAt  string                         `json:"promoted_at,omitempty"`
	ProgressAt  string                         `json:"progress_at,omitempty"`
	Assignee    string                         `json:"assignee,omitempty"`
	Words       string                         `json:"words,omitempty"`
	Reason      string                         `json:"reason,omitempty"`
	ErrorCode   string                         `json:"error_code,omitempty"`
	Overdue     bool                           `json:"overdue"`
	Promises    []instruction.Promise          `json:"promises,omitempty"`
	Imported    *instruction.ImportedLifecycle `json:"imported,omitempty"`
}

func ownerInstructionAge(instruction OwnerInstruction, now time.Time) (time.Duration, bool) {
	created, err := time.Parse(time.RFC3339Nano, instruction.Created)
	if err != nil {
		return 0, false
	}
	return now.Sub(created), true
}

func instructionProgressAt(index requestIndex, instruction OwnerInstruction) time.Time {
	var latest time.Time
	if instruction.Root == "" {
		return latest
	}
	for key, message := range index.s.Messages {
		if message.Namespace != instruction.Root || !isRequestKind(message.Kind) || !slices.Contains(message.Refs, instruction.ID) && !slices.Contains(message.Refs, instruction.PromotionID) {
			continue
		}
		opener := index.s.messageEnvelope(key)
		for _, handle := range opener.To {
			if handle != instruction.Assignee {
				continue
			}
			session, scoped := index.recipientOf(opener, handle)
			// The board lists base-root records only, so the assignee's
			// canonical seat is the base root: the same handle in a session
			// root is another agent and does not reset the clock.
			if !scoped || session != "" {
				continue
			}
			recipient := RequestRecipient{Handle: handle, Session: session, Scoped: scoped}
			recipient.DirectReplies = index.directReplies(opener, recipient.participant())
			progress := index.resolveRecipientProgress(opener, recipient)
			if progress != nil && progress.Created.After(latest) {
				latest = progress.Created
			}
		}
	}
	return latest
}

// ownerInstructionClock starts at promotion. ProjectSnapshot stores newer
// scoped assignee progress on the instruction for both full and check-only use.
func ownerInstructionClock(instruction OwnerInstruction) (time.Time, string) {
	clock, err := time.Parse(time.RFC3339Nano, instruction.PromotedAt)
	if err != nil {
		return time.Time{}, "promotion time unavailable"
	}
	basis := "promotion time (no newer assignee progress in referenced requests)"
	progressAt, err := time.Parse(time.RFC3339Nano, instruction.ProgressAt)
	if err == nil && progressAt.After(clock) {
		clock = progressAt
		basis = "latest assignee progress at " + clock.UTC().Format(time.RFC3339Nano)
	}
	return clock, basis
}

func ownerInstructionIsOverdue(instruction OwnerInstruction, now time.Time) bool {
	if instruction.State != "open" || instruction.Type == "standing_order" || instruction.PromotionID == "" || instruction.ErrorCode != "" {
		return false
	}
	clock, _ := ownerInstructionClock(instruction)
	return !clock.IsZero() && now.Sub(clock) >= ownerInstructionOverdueAfter
}

func cleanInstructionWords(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && isDisplayControl(r) {
			return '�'
		}
		return r
	}, s)
}

type instructionPageRow struct {
	OwnerInstruction
	Title       string
	Age         string
	Kind        string
	StateWord   string
	Clock       string
	PromiseRows []instructionPromiseRow
	CanAccept   bool
	AcceptCopy  string
	CanAct      bool
	CanAgain    bool
	// Closed marks a settled row, a deviation the owner accepted. Rules
	// shows it only under its All chip.
	Closed bool
}

func ownerInstructionAcceptCommand(row OwnerInstruction) string {
	return projectCommand(row.Root, "", reservedHuman, []string{"amq", "instruction", "accept", row.ID,
		"--expected", row.CurrentID, "--me", reservedHuman, "--json"})
}

// OwnerInstructionShowCommand inspects one owner record without dumping the
// shared capture thread. The route binds the command to its source project.
func OwnerInstructionShowCommand(root, session, id string) string {
	return projectCommand(root, session, reservedHuman, []string{"amq", "instruction", "show", id, "--me", reservedHuman, "--json"})
}

type instructionViewPage struct {
	Read      bool
	Truncated int
	Rows      []instructionPageRow
	// ReadError is one plain sentence for what the board could not read.
	ReadError string
	// Untracked counts, in words, the messages the owner typed that no
	// instruction tracks yet. It is empty when there are none.
	Untracked string
}

// instructionReadNotes words the instruction reads for the Rules page. The
// command line keeps ownerUnrecordedText; the page shows no read status
// words, only a failure or a count that needs the owner.
func instructionReadNotes(m Model) (readError, untracked string) {
	summary := ownerUnrecordedSummary(m)
	if summary.Count != nil && *summary.Count > 0 {
		count := *summary.Count
		untracked = fmt.Sprintf("%d messages you typed to your agents are not tracked as instructions yet.", count)
		oldest := "The oldest was typed "
		if count == 1 {
			untracked, oldest = "1 message you typed to your agents is not tracked as an instruction yet.", "It was typed "
		}
		if summary.OldestAgeSeconds != nil {
			untracked += " " + oldest + age(seconds(*summary.OldestAgeSeconds)) + " ago."
		}
	}
	if !m.InstructionsRead {
		return "Your one-time instructions could not be read. The rest of the board still works.", untracked
	}
	var failed []string
	if !summary.Read {
		failed = append(failed, "The board could not check for messages you typed that are not tracked yet.")
	}
	if m.InstructionHistoryUnread {
		failed = append(failed, "Older changes to these instructions are too large to read, so some may be missing.")
	}
	return strings.Join(failed, " "), untracked
}

func buildInstructionPage(m Model) instructionViewPage {
	page := instructionViewPage{Read: m.InstructionsRead, Truncated: m.InstructionsTruncated, Rows: []instructionPageRow{}}
	page.ReadError, page.Untracked = instructionReadNotes(m)
	if !m.InstructionsRead {
		return page
	}
	for _, instruction := range m.Instructions {
		display := instruction
		display.ID = clean(display.ID)
		display.Type = clean(display.Type)
		display.State = clean(display.State)
		display.Created = clean(display.Created)
		display.CurrentID = clean(display.CurrentID)
		display.AcceptedID = clean(display.AcceptedID)
		display.SourceSeat = clean(display.SourceSeat)
		display.PromotedBy = clean(display.PromotedBy)
		display.Assignee = clean(display.Assignee)
		display.Reason = clean(display.Reason)
		display.ErrorCode = clean(display.ErrorCode)
		display.Words = cleanInstructionWords(display.Words)
		display.Overdue = ownerInstructionIsOverdue(instruction, m.GeneratedAt)
		row := instructionPageRow{OwnerInstruction: display, Title: cleanTitle(clean(firstLine(instruction.Words))),
			PromiseRows: instructionPromiseRows(instruction, m.GeneratedAt),
			CanAct:      instruction.Imported == nil && instruction.State == "open" && instruction.ErrorCode == "" && instruction.CurrentID != ""}
		row.CanAccept = instruction.Imported == nil && instruction.State == "deviated" && instruction.ErrorCode == "" && instruction.AcceptedID == "" && instruction.CurrentID != ""
		if row.CanAccept {
			row.AcceptCopy = ownerInstructionAcceptCommand(instruction)
		}
		row.CanAgain = row.CanAct && instruction.Assignee != "" && instruction.Assignee != thread.HumanHandle
		row.Closed = instruction.State == "deviated" && instruction.AcceptedID != ""
		// A record whose proof failed has no words; its message id is not
		// AMQ words for the owner.
		if row.Title == "" {
			row.Title = "The words of this instruction could not be read"
		}
		if elapsed, ok := ownerInstructionAge(instruction, m.GeneratedAt); ok {
			if elapsed < 0 {
				elapsed = 0
			}
			row.Age = age(elapsed) + " ago"
		} else {
			row.Age = "creation time unknown"
		}
		row.Kind, row.StateWord = instructionKindWords(instruction.Type), instructionStateWords(instruction)
		if instruction.State == "open" && instruction.Type != "standing_order" && instruction.PromotionID != "" {
			row.Clock = instructionClockWords(instruction, m.GeneratedAt)
		}
		page.Rows = append(page.Rows, row)
	}
	return page
}

// instructionKindWords and instructionStateWords name a record's type and
// state on a page. The text face keeps the stored keys.
func instructionKindWords(kind string) string {
	switch kind {
	case "instruction":
		return "One-time instruction"
	case "standing_order":
		return "Standing rule"
	}
	return strings.ReplaceAll(clean(kind), "_", " ")
}

func instructionStateWords(instruction OwnerInstruction) string {
	switch instruction.State {
	case "deviated":
		if instruction.AcceptedID != "" {
			return "done another way, accepted"
		}
		return "done another way"
	case "error":
		return "history not readable"
	}
	return strings.ReplaceAll(clean(instruction.State), "_", " ")
}

// instructionClockWords says when an open instruction becomes overdue: a day
// after it was given, or after its assignee's last progress.
func instructionClockWords(instruction OwnerInstruction, now time.Time) string {
	clock, err := time.Parse(time.RFC3339Nano, instruction.PromotedAt)
	if err != nil {
		return "The board cannot tell when it was given, so it is never marked overdue."
	}
	limit := age(ownerInstructionOverdueAfter)
	if progressAt, err := time.Parse(time.RFC3339Nano, instruction.ProgressAt); err == nil && progressAt.After(clock) {
		return "Last progress " + age(now.Sub(progressAt)) + " ago. It is overdue after " + limit + " with no progress."
	}
	return "No progress yet. It is overdue " + limit + " after it was given."
}

// senderWords names a record's sender on a page: the owner is "you".
func senderWords(handle string) string {
	if handle == thread.HumanHandle {
		return "you"
	}
	return handle
}

func writeInstructions(b *strings.Builder, m Model) {
	b.WriteString(ownerUnrecordedText(ownerUnrecordedSummary(m)) + "\n")
	if !m.InstructionsRead {
		b.WriteString("Owner instructions not read.\n")
		return
	}
	fmt.Fprintf(b, "Owner instructions (%d open or deviated)\n", len(m.Instructions))
	if m.InstructionHistoryUnread {
		fmt.Fprintln(b, "Deviation history not read: it is too large to read.")
	}
	if m.InstructionsTruncated > 0 {
		fmt.Fprintf(b, "Earlier deviation history truncated: %d omitted.\n", m.InstructionsTruncated)
	}
	for _, instruction := range m.Instructions {
		fmt.Fprintf(b, "\n%s [%s/%s]", clean(instruction.ID), clean(instruction.Type), clean(instruction.State))
		if ownerInstructionIsOverdue(instruction, m.GeneratedAt) {
			b.WriteString(" [overdue]")
		}
		if instruction.Assignee != "" {
			fmt.Fprintf(b, " assignee=%s", clean(instruction.Assignee))
		}
		if instruction.Created != "" {
			fmt.Fprintf(b, " created=%s", clean(instruction.Created))
		}
		if instruction.SourceSeat != "" {
			fmt.Fprintf(b, " typed_in=%s", clean(instruction.SourceSeat))
		}
		if instruction.PromotedBy != "" {
			fmt.Fprintf(b, " promoted_by=%s", clean(instruction.PromotedBy))
		}
		b.WriteString("\n")
		if instruction.State == "open" && instruction.Type != "standing_order" && instruction.PromotionID != "" {
			_, basis := ownerInstructionClock(instruction)
			fmt.Fprintf(b, "  overdue clock: %s\n", basis)
		}
		if instruction.ErrorCode != "" {
			fmt.Fprintf(b, "  history error: %s\n", clean(instruction.ErrorCode))
		}
		if words := cleanInstructionWords(firstLine(instruction.Words)); words != "" {
			fmt.Fprintf(b, "  %s\n", words)
		}
		if instruction.Reason != "" {
			fmt.Fprintf(b, "  reason: %s\n", clean(firstLine(instruction.Reason)))
		}
		if instruction.AcceptedID != "" {
			fmt.Fprintf(b, "  deviation accepted: %s\n", clean(instruction.AcceptedID))
		}
		if instruction.Imported == nil && instruction.State == "deviated" && instruction.AcceptedID == "" && instruction.ErrorCode == "" && instruction.CurrentID != "" {
			fmt.Fprintf(b, "  %s\n", ownerInstructionAcceptCommand(instruction))
		}
		for _, promise := range instructionPromiseRows(instruction, m.GeneratedAt) {
			label := "PROMISE"
			if promise.Overdue {
				label = "PROMISE OVERDUE"
			}
			fmt.Fprintf(b, "  %s #%d due %s state=%s: %s\n", label, promise.Number, promise.Due, promise.State, firstLine(promise.Text))
			for _, redate := range promise.History {
				fmt.Fprintf(b, "    re-dated from %s at %s: %s\n", clean(redate.PreviousDue), clean(redate.RedatedAt), firstLine(redate.Reason))
			}
		}
	}
}

func ownerInstructionProblems(m Model, now time.Time) []Problem {
	var problems []Problem
	for _, instruction := range m.Instructions {
		if !ownerInstructionIsOverdue(instruction, now) {
			continue
		}
		clock, _ := ownerInstructionClock(instruction)
		problem := Problem{
			Kind:    ProblemInstructionOverdue,
			Request: instruction.ID,
			Handle:  instruction.Assignee,
			Text: fmt.Sprintf("Owner instruction %s has had no progress for %s. Open the owner instructions view for details.",
				clean(instruction.ID), now.Sub(clock).Round(time.Second)),
		}
		problems = append(problems, problem)
	}
	return problems
}
