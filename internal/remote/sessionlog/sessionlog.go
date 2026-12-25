// Package sessionlog reads the turns of a session from the record that its
// harness, or the AMQ bridge of the harness, writes: a Claude transcript, a
// Codex rollout or a pi activity file. Fold assigns transcript lines to turns
// by the ids their writer put on them (message.id on an assistant line,
// promptId on a user line), never by line order alone. The folds are pure: no
// clock, file or network.
package sessionlog

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

// End kinds of a turn.
const (
	EndDone           = "done"
	EndInterrupted    = "interrupted"
	EndUnfinished     = "unfinished"
	EndError          = "error"
	EndRefused        = "refused"
	EndSessionEnded   = "session ended"
	EndSessionCleared = "session cleared"
	// EndMirrorOff ends the post of a running turn when the owner turns the
	// mirror off.
	EndMirrorOff = "mirror off"
)

// Event kinds. Ended is a turn's first end; Continued changes a turn that
// already ended. Opened is a Claude turn's first assistant line that does
// not end it, Progress each later one: the turn still runs.
const (
	Opened    = "opened"
	Progress  = "progress"
	Ended     = "ended"
	Continued = "continued"
)

// Event is one turn change Fold reports, with the turn's value at that line.
// Tries counts the sends of the event whose outcome was unknown; Fold never
// sets it.
type Event struct {
	Kind  string `json:"kind"`
	Turn  Turn   `json:"turn"`
	Tries int    `json:"tries,omitempty"`
}

// ToolCount is how often a turn used one tool.
type ToolCount struct {
	Name string `json:"name"`
	N    int    `json:"n"`
}

// Turn is one turn of the session: what started it, the assistant messages
// it owns, and how it ended. Times are unix milliseconds.
type Turn struct {
	// ID is the opener's uuid; PromptID the opener's promptId.
	ID       string `json:"id"`
	PromptID string `json:"prompt_id,omitempty"`
	// Cause is what started the turn, as the post shows it.
	Cause      string      `json:"cause"`
	MessageIDs []string    `json:"message_ids,omitempty"`
	Tools      []ToolCount `json:"tools,omitempty"`
	// Text is the answer, trimmed, bounded by bound. For Claude it joins the
	// text blocks of TextID, the latest assistant message with text: a
	// message's later block extends it, another message's text replaces it.
	Text   string `json:"text,omitempty"`
	TextID string `json:"text_id,omitempty"`
	// StartTS is when the turn started: its opener's time, but not before
	// the previous turn's last line (an opener typed while that turn ran is
	// written with the time it was typed). FirstAssistantTS is the time of
	// the turn's first assistant line, LastTS that of its last line.
	StartTS          int64  `json:"start_ts,omitempty"`
	FirstAssistantTS int64  `json:"first_assistant_ts,omitempty"`
	LastTS           int64  `json:"last_ts,omitempty"`
	End              string `json:"end,omitempty"`
	// Earlier counts the turns of a backlog that were dropped before it.
	Earlier int `json:"earlier,omitempty"`

	// Interrupted is set once the turn saw the interrupt text; Halted from
	// that text until the turn's next assistant line, while the running
	// turn shows as interrupted.
	Interrupted bool `json:"interrupted,omitempty"`
	Halted      bool `json:"halted,omitempty"`
	// ClosingEnd is the end kind of the turn's closing message, "" until
	// one arrived; Closing is that message's id. The turn ends at the
	// message's text, or at the first line that is not part of it.
	Closing    string `json:"closing,omitempty"`
	ClosingEnd string `json:"closing_end,omitempty"`
	// Reopened is the end kind of an ended turn that a Stop hook continued,
	// "" otherwise; Resumed is set once it has an assistant line again. Its
	// next end is a Continued event, or, with nothing new, its old end.
	Reopened string `json:"reopened,omitempty"`
	Resumed  bool   `json:"resumed,omitempty"`

	// Prompted is set once a Codex turn read its first user message, Final
	// once its Text is a final answer, which commentary never replaces.
	Prompted bool `json:"prompted,omitempty"`
	Final    bool `json:"final,omitempty"`

	// Answered is set once the turn answered a Buzz message. The carrier
	// posts that answer in the channel itself, so the turn's post omits it.
	Answered bool `json:"answered,omitempty"`
}

func (t Turn) clone() Turn {
	t.MessageIDs = append([]string(nil), t.MessageIDs...)
	t.Tools = append([]ToolCount(nil), t.Tools...)
	return t
}

// view is t as a running turn's event carries it: without its message ids,
// which only the fold reads, so an event costs no more as the turn grows.
func (t Turn) view() Turn {
	t.MessageIDs = nil
	t.Tools = append([]ToolCount(nil), t.Tools...)
	return t
}

func (t *Turn) owns(id string) bool {
	return t != nil && id != "" && contains(t.MessageIDs, id)
}

func (t *Turn) touch(ts int64) {
	t.LastTS = max(t.LastTS, ts)
}

func contains(ids []string, id string) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// State is the fold between lines: the open turn and the last ended one.
type State struct {
	Open *Turn `json:"open,omitempty"`
	Last *Turn `json:"last,omitempty"`
}

func (st State) clone() State {
	if st.Open != nil {
		t := st.Open.clone()
		st.Open = &t
	}
	if st.Last != nil {
		t := st.Last.clone()
		st.Last = &t
	}
	return st
}

// fork is st for the next line of a Claude transcript. Message ids are only
// appended, so the new state shares them with st: folding one line costs
// no more as a turn grows. A state must be folded once; fold its fork.
func (st State) fork() State {
	for _, t := range []**Turn{&st.Open, &st.Last} {
		if *t != nil {
			c := **t
			c.Tools = append([]ToolCount(nil), c.Tools...)
			*t = &c
		}
	}
	return st
}

// Carried reports whether a frame msg_id is one the binding's carrier sent.
type Carried func(msgID string) bool

func (c Carried) has(msgID string) bool { return c != nil && msgID != "" && c(msgID) }

// Fold applies one transcript line. The end check runs before the line is
// classified, so a line that ends a turn waiting for its closing text is
// then classified with no turn open. A sidechain line and every type other
// than user and assistant (an absorbed frame parses as user) is skipped.
// The returned state shares storage with st, which must not be folded
// again.
func Fold(st State, l claude.TranscriptLine, carried Carried) (State, []Event) {
	if l.Sidechain || l.Type != "user" && l.Type != "assistant" {
		return st, nil
	}
	st = st.fork()
	var out []Event
	if o := st.Open; o != nil && o.ClosingEnd != "" && (l.Type == "user" || l.MessageID != o.Closing) {
		out = st.end(o.ClosingEnd, out)
	}
	if l.Type == "assistant" {
		return st, st.assistant(l, out)
	}
	return st, st.user(l, carried, out)
}

// Close ends the open turn with kind (the session ended or was cleared).
func Close(st State, kind string) (State, []Event) {
	if st.Open == nil {
		return st, nil
	}
	st = st.clone()
	return st, st.end(kind, nil)
}

// end moves the open turn to Last. A turn with no assistant line emits
// nothing.
func (st *State) end(kind string, out []Event) []Event {
	t := st.Open
	st.Open, st.Last = nil, t
	t.End, t.Closing, t.ClosingEnd = kind, "", ""
	ev := Ended
	if t.Reopened != "" {
		prev, resumed := t.Reopened, t.Resumed
		t.Reopened, t.Resumed = "", false
		if !resumed {
			t.End = prev
			return out
		}
		ev = Continued
	}
	if len(t.MessageIDs) == 0 {
		return out
	}
	return append(out, Event{Kind: ev, Turn: t.clone()})
}

// assistant adds the line to the turn that owns its message.id, else to
// the open turn, which then owns the id. A line on the last ended turn
// changes that turn. A line on the open turn that does not end it reports
// Opened when it is the turn's first assistant line, else Progress.
func (st *State) assistant(l claude.TranscriptLine, out []Event) []Event {
	t := st.Open
	switch {
	case st.Open.owns(l.MessageID):
	case st.Last.owns(l.MessageID):
		t = st.Last
	case t != nil && l.MessageID != "":
		t.MessageIDs = append(t.MessageIDs, l.MessageID)
	}
	if t == nil {
		return out
	}
	text := ""
	for _, b := range l.Blocks {
		switch b.Type {
		case "tool_use":
			t.count(b.Name)
		case "text":
			text = strings.TrimSpace(strings.Join([]string{text, b.Text}, "\n"))
		}
	}
	if text != "" {
		if l.MessageID != "" && l.MessageID == t.TextID {
			text = t.Text + "\n" + text
		}
		t.Text, t.TextID = bound(text), l.MessageID
	}
	first := t.FirstAssistantTS == 0
	if first {
		t.FirstAssistantTS = l.TS
	}
	t.touch(l.TS)
	if t == st.Last {
		return append(out, Event{Kind: Continued, Turn: t.clone()})
	}
	t.Resumed, t.Halted = t.Reopened != "", false
	if l.MessageID == "" && len(t.MessageIDs) == 0 {
		// An assistant line with no id still makes the turn one with an
		// answer.
		t.MessageIDs = append(t.MessageIDs, l.UUID)
	}
	if t.ClosingEnd == "" {
		if kind := endKind(l); kind != "" {
			t.Closing, t.ClosingEnd = l.MessageID, kind
		}
	}
	if t.ClosingEnd != "" && l.MessageID == t.Closing && text != "" {
		return st.end(t.ClosingEnd, out)
	}
	if first {
		return append(out, Event{Kind: Opened, Turn: t.clone()})
	}
	return append(out, Event{Kind: Progress, Turn: t.view()})
}

func (t *Turn) count(name string) {
	if name == "" {
		return
	}
	for i := range t.Tools {
		if t.Tools[i].Name == name {
			t.Tools[i].N++
			return
		}
	}
	t.Tools = append(t.Tools, ToolCount{Name: name, N: 1})
}

// endKind is the end a closing message gives, "" for a line that is not
// one: an API error line ends as error, refusal as refused, end_turn and
// stop_sequence as done.
func endKind(l claude.TranscriptLine) string {
	switch {
	case l.StopReason != "end_turn" && l.StopReason != "stop_sequence" && l.StopReason != "refusal":
		return ""
	case l.APIError:
		return EndError
	case l.StopReason == "refusal":
		return EndRefused
	}
	return EndDone
}

// localPrefixes open the user lines of a terminal shell command or local
// command; they never reach Buzz.
var localPrefixes = []string{"<bash-input>", "<bash-stdout>", "<bash-stderr>", "<local-command-"}

func (st *State) user(l claude.TranscriptLine, carried Carried, out []Event) []Event {
	text, hasText, result := "", false, false
	for _, b := range l.Blocks {
		switch b.Type {
		case "text":
			if !hasText {
				text, hasText = b.Text, true
			}
		case "tool_result":
			result = true
		}
	}
	o := st.Open
	switch {
	case l.Absorbed:
		if o != nil {
			if carried.has(l.MsgID) {
				o.AnsweredBuzz()
			}
			o.touch(l.TS)
		}
		return out
	case o != nil && l.PromptID != "" && l.PromptID == o.PromptID:
		o.touch(l.TS)
		if strings.HasPrefix(text, claude.InterruptPrefix) {
			return o.halt(out)
		}
		return out
	case o == nil && strings.HasPrefix(text, "<bash-input>"):
		// A shell command typed with no turn open starts one, which posts
		// only if the model answers it. The command itself is never shown.
		st.open(l, "shell command")
		return out
	case hasPrefix(text, localPrefixes...):
		return out
	case o == nil && l.Meta && !metaOpener(l) && st.Last != nil && l.PromptID != "" && l.PromptID == st.Last.PromptID:
		// Stop hook feedback: the ended turn goes on.
		st.Open, st.Last = st.Last, nil
		st.Open.Reopened, st.Open.End = st.Open.End, ""
		st.Open.touch(l.TS)
		return out
	case strings.HasPrefix(text, claude.InterruptPrefix):
		// The interrupt text can carry the next prompt's promptId: it marks
		// the running turn and never starts one.
		if o != nil {
			o.touch(l.TS)
			return o.halt(out)
		}
		return out
	case !hasText || result || l.CompactSummary || l.VisibleOnly || l.Meta && !metaOpener(l):
		return out
	}
	if o != nil {
		kind := EndUnfinished
		if o.Interrupted {
			kind = EndInterrupted
		}
		out = st.end(kind, out)
	}
	t := st.open(l, "")
	switch {
	case l.OriginKind == "peer" && carried.has(l.MsgID):
		t.Cause, t.Answered = CauseBuzz, true
	case harness.IsDoorbell(promptCause(text)):
		// Typed into the terminal, or sent as a peer frame by a native wake.
		t.Cause = CauseMail
	case l.OriginKind == "peer", l.OriginKind == "" && l.CrossSession:
		t.Cause = "message from another session"
	case l.OriginKind == "task-notification":
		t.Cause = CauseTask
	case l.OriginKind == "auto-continuation":
		t.Cause = "continued"
	case l.TurnOrigin == "scheduled":
		t.Cause = "scheduled task"
	default:
		t.Cause = promptCause(text)
	}
	return out
}

// halt marks the running turn interrupted. A turn the mirror shows (one
// with an assistant line) reports Progress the first time, so its post
// stops showing it running.
func (t *Turn) halt(out []Event) []Event {
	t.Interrupted = true
	if t.Halted || t.FirstAssistantTS == 0 {
		return out
	}
	t.Halted = true
	return append(out, Event{Kind: Progress, Turn: t.view()})
}

// metaOpener reports whether a harness-injected (meta) line starts a turn:
// an auto-continuation, a background task's notification, or a scheduled
// fire.
func metaOpener(l claude.TranscriptLine) bool {
	return l.OriginKind == "auto-continuation" || l.OriginKind == "task-notification" || l.TurnOrigin == "scheduled"
}

// open makes l the opener of the open turn. The turn starts no earlier than
// the previous turn's last line.
func (st *State) open(l claude.TranscriptLine, cause string) *Turn {
	t := &Turn{ID: l.UUID, PromptID: l.PromptID, Cause: cause, StartTS: l.TS, LastTS: l.TS}
	if st.Last != nil {
		t.StartTS = max(t.StartTS, st.Last.LastTS)
	}
	st.Open = t
	return t
}

func hasPrefix(s string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// CauseBuzz names a turn that answered a Buzz message. CauseMail names a
// turn the AMQ doorbell started, CauseTask one a background task's
// notification started: neither tells whose message the turn answered.
const (
	CauseBuzz = "Buzz"
	CauseMail = "AMQ message"
	CauseTask = "background task finished"
)

// BuzzReplaces reports whether a turn with cause shows Buzz once it answered
// a Buzz message: its cause does not name the message it answered.
func BuzzReplaces(cause string) bool { return cause == CauseMail || cause == CauseTask }

// AnsweredBuzz records that t answered a Buzz message: a frame the carrier
// sent reached it, or it replied to a Buzz message. Its cause becomes Buzz
// where BuzzReplaces it, so the owner finds the answer by that label.
func (t *Turn) AnsweredBuzz() {
	t.Answered = true
	if BuzzReplaces(t.Cause) {
		t.Cause = CauseBuzz
	}
}

// causeMax bounds the prompt text a post shows, in characters.
const causeMax = 200

var (
	commandName = regexp.MustCompile(`<command-name>([^<]*)</command-name>`)
	leadingTag  = regexp.MustCompile(`^<([A-Za-z][A-Za-z0-9_-]*)[^>]*>`)
)

// markupCauses name a prompt that starts with harness markup.
const (
	causeTeammate  = "message from a teammate"
	teammatePrefix = "<teammate-message"
)

var markupCauses = []struct{ prefix, cause string }{
	{"[Image", "image"},
	{"<pasted_content", "pasted text"},
	{teammatePrefix, causeTeammate},
}

// promptCause is a typed prompt as the post shows it: a slash command's
// name; a name for an image, pasted text or a teammate's message; else the
// first line of its text outside leading tags, at most causeMax characters,
// or "prompt" when no text is outside them.
func promptCause(text string) string {
	if m := commandName.FindStringSubmatch(text); m != nil {
		return strings.TrimSpace(m[1])
	}
	text = strings.TrimSpace(text)
	for _, m := range markupCauses {
		if strings.HasPrefix(text, m.prefix) {
			return m.cause
		}
	}
	tagged := false
	for {
		m := leadingTag.FindStringSubmatch(text)
		if m == nil {
			break
		}
		tagged = true
		rest := text[len(m[0]):]
		if _, after, ok := strings.Cut(rest, "</"+m[1]+">"); ok {
			rest = after
		}
		text = strings.TrimSpace(rest)
	}
	first, _, _ := strings.Cut(text, "\n")
	first = strings.TrimSpace(first)
	if first == "" && tagged {
		return "prompt"
	}
	if r := []rune(first); len(r) > causeMax {
		first = string(r[:causeMax]) + "…"
	}
	return first
}

// TextMax bounds the answer text of a post, in bytes.
const TextMax = 3500

// bound keeps the first TextMax+1 bytes of text, extended to the next rune
// start: enough for cut to give the same post, whatever the text's length.
func bound(text string) string {
	if len(text) <= TextMax+1 {
		return text
	}
	end := TextMax + 1
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end++
	}
	return text[:end]
}
