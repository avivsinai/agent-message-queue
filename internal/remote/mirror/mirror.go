// Package mirror is the view of a session's turns in its Buzz channel.
// Fold assigns transcript lines to turns by the ids their writer put on them
// (message.id on an assistant line, promptId on a user line), never by line
// order alone. Render makes the one post that shows a turn, running or
// ended.
// Both are pure: no clock, file or network. The machine agent's tick reads
// the transcript, claims each post and sends it.
package mirror

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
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

// cutNote ends an answer that was cut.
const cutNote = "… (cut; the full answer is in the session)"

// Render is the one post that shows t:
//
//	▶ <cause>
//	<mark> <N tools (names)> · <duration>
//	<final assistant text>
//
// A turn that still runs (no End) shows the first two lines only; a running
// turn the user interrupted shows as interrupted. A turn that answered Buzz
// (Answered) also shows the first two lines only: the carrier posts that
// answer as its own top-level post in the same channel.
func Render(t Turn) string {
	var b strings.Builder
	b.WriteString("▶ " + t.Cause + "\n")
	mark := endMark(t.End)
	if t.End == "" && t.Halted {
		mark = endMark(EndInterrupted)
	}
	parts := []string{mark}
	if n := toolTotal(t.Tools); n > 0 {
		names := make([]string, 0, len(t.Tools))
		for _, c := range t.Tools {
			if c.N > 1 {
				names = append(names, fmt.Sprintf("%s ×%d", c.Name, c.N))
			} else {
				names = append(names, c.Name)
			}
		}
		unit := "tools"
		if n == 1 {
			unit = "tool"
		}
		parts = append(parts, fmt.Sprintf("%d %s (%s)", n, unit, strings.Join(names, ", ")))
	}
	if t.StartTS > 0 && t.LastTS >= t.StartTS {
		parts = append(parts, (time.Duration(t.LastTS-t.StartTS) * time.Millisecond).Round(time.Second).String())
	}
	b.WriteString(parts[0])
	for i, p := range parts[1:] {
		if i == 0 && t.End == EndDone {
			b.WriteString(" " + p)
			continue
		}
		b.WriteString(" · " + p)
	}
	if text := t.Text; text != "" && t.End != "" && !t.Answered {
		b.WriteString("\n" + cut(text))
	}
	if t.Earlier > 0 {
		fmt.Fprintf(&b, "\n(+%d earlier turns not shown)", t.Earlier)
	}
	return Unmention(b.String())
}

// Fingerprint identifies everything Render shows of t except the elapsed
// time: a post changed exactly when its fingerprint did.
func Fingerprint(t Turn) string {
	t.StartTS, t.LastTS = 0, 0
	sum := sha256.Sum256([]byte(Render(t)))
	return hex.EncodeToString(sum[:])
}

// wordJoiner is invisible and is not a name character.
const wordJoiner = "\u2060"

// Unmention puts a word joiner after each "@" that starts a word, so a post
// never mentions anyone. Buzz reads "@name" after a space or at the start
// as a mention: it refuses a post whose name matches no channel member, and
// pings a member whose name matches.
func Unmention(s string) string {
	var b strings.Builder
	for i, r := range s {
		b.WriteRune(r)
		if r == '@' && (i == 0 || strings.IndexByte(" \t\n\v\f\r", s[i-1]) >= 0) {
			b.WriteString(wordJoiner)
		}
	}
	return b.String()
}

// openFence returns the length of an unclosed backtick fence. A fence starts
// after at most three spaces and its info string has no backtick; its closing
// line has only whitespace after it.
func openFence(s string) int {
	fence := 0
	for line := range strings.Lines(s) {
		start := 0
		for start < len(line) && line[start] == ' ' {
			start++
		}
		end := start
		for end < len(line) && line[end] == '`' {
			end++
		}
		n := end - start
		switch {
		case start > 3 || n < 3:
		case fence == 0 && !strings.Contains(line[end:], "`"):
			fence = n
		case n >= fence && strings.TrimSpace(line[end:]) == "":
			fence = 0
		}
	}
	return fence
}

func endMark(kind string) string {
	switch kind {
	case "":
		return "… running"
	case EndDone:
		return "✓"
	case EndSessionEnded, EndSessionCleared, EndMirrorOff:
		return "■ ended (" + kind + ")"
	}
	return "✗ " + kind
}

func toolTotal(tools []ToolCount) int {
	n := 0
	for _, c := range tools {
		n += c.N
	}
	return n
}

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

// cut bounds an answer at TextMax bytes (CutAt).
func cut(text string) string { return CutAt(text, TextMax) }

// CutAt bounds text at limit bytes, at a line end where one falls inside the
// bound, closes an open code fence, and ends it with the cut note. Text
// within limit is returned as is; a limit of zero leaves the note alone.
func CutAt(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	end := max(limit, 0)
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	if i := strings.LastIndexByte(text[:end], '\n'); i > 0 {
		end = i
	}
	kept := strings.TrimRight(text[:end], "\n")
	if fence := openFence(kept); fence > 0 {
		kept += "\n" + strings.Repeat("`", fence)
	}
	if kept == "" {
		return cutNote
	}
	return kept + "\n" + cutNote
}

// Root is the mirror's state directory, beside the binding file:
// ~/.amq/remote/mirror. Each binding has a directory below it.
func Root() (string, error) {
	path, err := binding.Path()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), "mirror"), nil
}

// Mode selects which turns the mirror posts.
type Mode string

const (
	ModeOn  Mode = "on"
	ModeOff Mode = "off"
)

// Each marker records an explicit choice. No marker means the off default.
// The legacy people marker also reads off; the next mode write removes it.
const (
	onFile           = "on"
	offFile          = "off"
	legacyPeopleFile = "people"
)

// ModeOf reports the mirror mode of the binding whose mirror directory is dir.
// Positive on evidence is necessary but not sufficient: a concurrent off
// decision may have installed an exclusion since that evidence was read.
// Every missing or ambiguous exclusion read therefore defaults off.
func ModeOf(dir string) Mode {
	on, err := regularMarker(dir, onFile)
	if err != nil {
		return ModeOff
	}
	legacyOn := false
	if !on {
		// Before the on marker existed, every explicit mode decision wrote
		// switched, including off and people. Read it directly: presence checked
		// before a read is not positive evidence if a cleanup removes the file
		// between the calls.
		raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(dir, switchedFile), 64)
		switch {
		case err == nil:
			var at time.Time
			if err := at.UnmarshalText(bytes.TrimSpace(raw)); err != nil {
				return ModeOff
			}
			legacyOn = true
		case !errors.Is(err, os.ErrNotExist):
			return ModeOff
		}
	}
	if !on && !legacyOn {
		return ModeOff
	}
	for _, exclusion := range []string{offFile, legacyPeopleFile} {
		present, err := regularMarker(dir, exclusion)
		if err != nil || present {
			return ModeOff
		}
	}
	return ModeOn
}

func regularMarker(dir, name string) (bool, error) {
	fi, err := os.Lstat(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() {
		return false, fmt.Errorf("mirror marker %s is not a regular file", name)
	}
	return true, nil
}

func marker(dir, name string) bool {
	present, _ := regularMarker(dir, name)
	return present
}

// switchedFile holds when the decision that set the current switch was
// made (RFC 3339). Without it an off marker holds the decision it fenced;
// legacy empty off markers use their modification time. switchLockFile
// serializes the switch.
const (
	switchedFile   = "switched"
	switchLockFile = switchedFile + ".lock"
)

// SetMode sets the mirror mode from this machine's terminal, as a decision now.
// The machine agent reads it every tick: off still folds but queues nothing,
// so turning on posts no turn from the off time.
func SetMode(name string, mode Mode) error {
	_, err := setSwitch(name, mode, time.Time{})
	return err
}

// SwitchMode applies an owner's mode decision made at at, unless a later
// decision already set the mode. A zero time applies nothing.
func SwitchMode(name string, mode Mode, at time.Time) (applied bool, err error) {
	if at.IsZero() {
		return false, nil
	}
	return setSwitch(name, mode, at)
}

// setSwitch records off and the decision time before it enables on, under
// the switch lock. An on that cannot record its decision stays off, so an
// older signed decision cannot enable it later. A zero at is a terminal
// decision: made now, and never before the current one; it applies over an
// unreadable decision time and replaces it. An owner decision is refused
// while that time is unreadable.
func setSwitch(name string, mode Mode, at time.Time) (applied bool, err error) {
	switch mode {
	case ModeOn, ModeOff:
	default:
		return false, fmt.Errorf("invalid mirror mode %q", mode)
	}
	dir, err := DirFor(name)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	err = lock.WithExclusiveFileLock(filepath.Join(dir, switchLockFile), func() error {
		since, err := switchedAt(dir)
		switch {
		case err != nil && !at.IsZero():
			return err
		case at.IsZero():
			at = time.Now()
			if at.Before(since) {
				at = since
			}
		case !at.After(since):
			return nil
		}
		stamp, err := at.UTC().MarshalText()
		if err != nil {
			return err
		}
		// Fence older decisions before a markerless binding can expose on.
		// Once on is already visible, keep it visible: only the decision
		// timestamp needs rewriting. A protective off here would let a
		// concurrent mirror tick end the running turn and drop queued events.
		if mode != ModeOn || ModeOf(dir) != ModeOn {
			if err := writeMode(dir, ModeOff); err != nil {
				return err
			}
			// Persist the attempted decision on the protective marker before
			// recording the switch. If the latter fails, the same signed
			// decision cannot date after the marker's filesystem mtime and
			// enable on after repair.
			if _, err := fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(filepath.Base(dir), offFile), stamp, 0o600); err != nil {
				return err
			}
		}
		if _, err := fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(filepath.Base(dir), switchedFile), stamp, 0o600); err != nil {
			return err
		}
		if mode == ModeOff {
			// The protective off above already wrote the marker and removed on.
			applied = true
			return nil
		}
		if ModeOf(dir) != ModeOn {
			if err := writeMode(dir, mode); err != nil {
				return err
			}
		}
		applied = true
		return nil
	})
	return applied, err
}

// switchedAt is when the current switch was decided. With no switchedFile
// it is the decision recorded on the off marker, or the modification time of
// a legacy empty marker. A decision time that cannot be read or parsed is an
// error: no decision may be dated before it.
func switchedAt(dir string) (time.Time, error) {
	raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(dir, switchedFile), 64)
	if errors.Is(err, os.ErrNotExist) {
		raw, err = fsq.ReadRegularNoFollowBounded(filepath.Join(dir, offFile), 64)
		if errors.Is(err, os.ErrNotExist) {
			return time.Time{}, nil
		}
		if err != nil {
			return time.Time{}, fmt.Errorf("mirror switch fence: %w", err)
		}
		if len(bytes.TrimSpace(raw)) != 0 {
			var at time.Time
			if err := at.UnmarshalText(bytes.TrimSpace(raw)); err != nil {
				return time.Time{}, fmt.Errorf("mirror switch fence: %w", err)
			}
			return at, nil
		}
		fi, err := os.Lstat(filepath.Join(dir, offFile))
		if err != nil {
			return time.Time{}, fmt.Errorf("mirror switch fence: %w", err)
		}
		return fi.ModTime(), nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("mirror switch time: %w", err)
	}
	var at time.Time
	if err := at.UnmarshalText(bytes.TrimSpace(raw)); err != nil {
		return time.Time{}, fmt.Errorf("mirror switch time: %w", err)
	}
	return at, nil
}

func writeMode(dir string, mode Mode) error {
	// Keep off present until on exists. It also overrides a legacy people
	// marker, which every explicit mode write removes.
	if err := writeMarker(dir, offFile, true); err != nil {
		return err
	}
	if mode == ModeOn {
		if err := writeMarker(dir, onFile, true); err != nil {
			return err
		}
	} else if err := writeMarker(dir, onFile, false); err != nil {
		return err
	}
	if err := writeMarker(dir, legacyPeopleFile, false); err != nil {
		return err
	}
	if mode == ModeOff {
		return nil
	}
	return writeMarker(dir, offFile, false)
}

func writeMarker(dir, file string, present bool) error {
	path := filepath.Join(dir, file)
	if !present {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		fi, statErr := os.Lstat(path)
		if statErr != nil {
			return statErr
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("mirror marker %s is not a regular file", path)
		}
		return nil
	}
	if err != nil {
		return err
	}
	return f.Close()
}

// DirFor is binding name's mirror directory; it is not created.
func DirFor(name string) (string, error) {
	if name != binding.LegacyName {
		if err := binding.ValidName(name); err != nil {
			return "", err
		}
	}
	root, err := Root()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, name), nil
}

// ClearState removes an ended binding's mirror state from its directory dir
// but keeps the mode files (the markers, the switch time and its lock), so
// a session that attaches again under the same name keeps the mode it chose
// and the owner-decision time rule. A directory with no mode file left is
// removed. It removes all it can and returns the first error.
//
// SHORTCUT: the mode stays in the run-state directory, so the machine
// agent's sweep reads each kept directory again on every mirror tick (about
// 10 syscalls each; bounded, like binding tombstones, by the distinct binding
// names). If ended names reach the hundreds, move the mode files to their own
// directory outside Root and let the sweep remove the whole directory again.
func ClearState(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	kept := false
	var first error
	for _, e := range entries {
		switch e.Name() {
		case onFile, offFile, legacyPeopleFile, switchedFile, switchLockFile:
			kept = true
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil && first == nil {
			first = err
		}
	}
	if kept || first != nil {
		return first
	}
	return os.Remove(dir)
}

// msgIDRe matches what a native carrier sends a request as: a frame msg_id,
// or a request reference.
var msgIDRe = regexp.MustCompile(`^(?:[0-9a-f-]{1,64}|` + protocol.RefPrefix + `[a-z2-7]{16,` + strconv.Itoa(protocol.MaxRefLen) + `})$`)

// RecordCarried records, synced, that the native carrier of binding name
// sends a frame with msgID. It is written before the frame is sent, so a
// transcript line with that msg_id always finds it.
func RecordCarried(name, msgID string) error {
	if !msgIDRe.MatchString(msgID) {
		return fmt.Errorf("msg_id %q is not a frame msg_id or a request reference", msgID)
	}
	dir, err := DirFor(name)
	if err != nil {
		return err
	}
	dir = filepath.Join(dir, "carrier")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_, err = fsq.CreateNewFile(filepath.Join(dir, msgID), nil, 0o600)
	return err
}

// CarriedIn is the Carried of the mirror directory dir.
func CarriedIn(dir string) Carried {
	return func(msgID string) bool {
		if !msgIDRe.MatchString(msgID) {
			return false
		}
		fi, err := os.Lstat(filepath.Join(dir, "carrier", msgID))
		return err == nil && fi.Mode().IsRegular()
	}
}
