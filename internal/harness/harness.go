// Package harness holds the facts AMQ knows about each agent harness binary:
// its stable name, how coop exec names its session, how resume flags read,
// and how a wake types into it. It is the one table keyed by executable
// basename. Recognizing a harness never implies that managed launch has an
// adapter for it.
package harness

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
)

// Stable harness names: the discovery identity of a harness, independent of
// the provider names launch.json and launch records store.
const (
	Claude   = "claude"
	Codex    = "codex"
	Cursor   = "cursor"
	Grok     = "grok"
	Pi       = "pi"
	Agy      = "agy"
	OpenCode = "opencode"
	// Owner is a turn-opening prompt a person typed. Every turn-starting
	// row that is neither a wake's line nor a row the harness wrote
	// itself is one, slash commands included.
	Owner = "owner"
	// Other is any program not in the table. It gets generic behavior,
	// never a guess from the handle or from argument text.
	Other = "other"
)

// Doorbell is the prompt a wake types into a harness when mail arrives. A
// reader of the harness's transcript knows a turn the doorbell started by
// this exact text, or by LegacyDoorbell.
const Doorbell = ": AMQ doorbell run amq drain --for-turn then act on actionable mail"

// LegacyDoorbell is the doorbell an older wake, hook or pi bridge types.
// Transcripts and queued prompts can still hold it.
const LegacyDoorbell = ": AMQ doorbell run amq drain --include-body then act on it"

// FallbackDoorbell is the notice an older wake loop types when it cannot
// inject (internal/cli's emitScanFallback types it through the same
// emit path as a doorbell).
const FallbackDoorbell = "AMQ messages may be pending; run amq drain --include-body"

// UrgentSteerLine is the fixed steered message in Pi bridge protocol
// revision 10. It is transport text, never typed owner evidence.
const UrgentSteerLine = "AMQ urgent mail arrived during this turn. Run `amq drain --for-turn` now and act on the urgent mail. Do not abandon or repeat the current task."

// fallbackDoorbell is the matcher-local spelling.
const fallbackDoorbell = FallbackDoorbell

// IsDoorbell reports whether text, without surrounding space, is a doorbell.
func IsDoorbell(text string) bool {
	text = strings.TrimSpace(text)
	return text == Doorbell || text == LegacyDoorbell
}

// StartsWithDoorbell reports whether text, without leading space, begins
// with a doorbell.
func StartsWithDoorbell(text string) bool {
	text = strings.TrimSpace(text)
	return strings.HasPrefix(text, Doorbell) || strings.HasPrefix(text, LegacyDoorbell)
}

// wakePrefixes are the lines a wake types, longest first. A prompt starts
// a doorbell turn when, after wrappers come off, its text opens with one
// of these; text after it is a queued prompt the wake was joined with, and
// the turn is still the wake's.
var wakePrefixes = []string{
	Doorbell,
	LegacyDoorbell,
	": " + fallbackDoorbell,
	fallbackDoorbell,
}

// wrapperTags are the envelope tags a delivery record wraps a typed line
// (or a notice) in. A row fully wrapped in one of them strips to its
// content, outermost first.
var wrapperTags = []string{
	"<cross-session-message",
	"<task-notification>",
	"<system-reminder>",
}

func wrapperClose(open string) string {
	name := strings.TrimSuffix(open, ">")
	if i := strings.IndexByte(name, ' '); i >= 0 {
		name = name[:i]
	}
	return "</" + name[1:] + ">"
}

// stopHookFeedbackOpen is the fixed opening of a Claude Code Stop-hook
// feedback row: the task-notification wrapper whose summary names the
// feedback, then the system-reminder whose text names the blocking error.
// The envelope is the harness's own; a person's prose never opens with it.
const stopHookFeedbackOpen = "<task-notification>\n<summary>Stop hook feedback</summary>\n</task-notification>\n<system-reminder>\nStop hook blocking error from command \""

// stopHookFeedback reports whether a row is the harness's own Stop-hook
// feedback envelope, which opens with the fixed wrapper-and-reminder text.
func stopHookFeedback(text string) bool {
	return strings.HasPrefix(text, stopHookFeedbackOpen)
}

// wakeLineAfterCommandColon reports whether the unwrapped text holds a
// wake line right after the envelope's command quote (\"...\": <line>).
// The quote's colon is the last `\": ` in the row: the wake's line is the
// envelope's payload, so it starts there and runs to the end of its line.
func wakeLineAfterCommandColon(t string) bool {
	i := strings.LastIndex(t, `": `)
	if i < 0 {
		return false
	}
	line := t[i+3:]
	if n := strings.IndexByte(line, '\n'); n >= 0 {
		line = line[:n]
	}
	for _, p := range wakePrefixes {
		if strings.TrimSpace(line) == p {
			return true
		}
	}
	return false
}

// unwrapDelivery strips full-wrap envelope tags, outermost first, as far
// as they go: a peer-delivered line rides in a cross-session-message
// envelope, a hook-attached one in a task-notification or system-reminder
// row. Text between wrappers is harness prose. A row that opens with an
// unmatched wrapper of this kind is a note the harness wrote and unwraps
// to itself; the caller classes it other.
func unwrapDelivery(text string) string {
	for range 16 {
		t := strings.TrimSpace(text)
		stripped := false
		for _, open := range wrapperTags {
			if !strings.HasPrefix(t, open) {
				continue
			}
			close := wrapperClose(open)
			if !strings.HasSuffix(t, close) {
				// The wrapper does not close the row (a Stop-hook row
				// opens with one unmatched tag): nothing here strips.
				break
			}
			inner := t[len(open) : len(t)-len(close)]
			if open == "<cross-session-message" {
				// The envelope's open tag carries attributes and ends at
				// its first '>', followed by one newline.
				i := strings.IndexByte(inner, '>')
				if i < 0 {
					return t
				}
				inner = strings.TrimPrefix(inner[i+1:], "\n")
			}
			text = strings.TrimSuffix(strings.TrimPrefix(inner, "\n"), "\n")
			stripped = true
			break
		}
		if !stripped {
			return t
		}
	}
	return strings.TrimSpace(text)
}

// startsWakeLine reports whether s opens with a line the wake delivers.
func startsWakeLine(s string) bool {
	for _, p := range wakePrefixes {
		if strings.HasPrefix(s, p) {
			// The fallback notice is a wake line only as its own
			// sentence: a longer text that opens with it is the
			// person's, who quoted the notice and went on.
			if p == fallbackDoorbell && len(s) > len(p) && s[len(p)] != '\n' {
				continue
			}
			return true
		}
	}
	return false
}

// WakeTurnClass classes the text of a turn-starting row: doorbell when the
// wake's line opens it, after the known wrappers come off — a wake line as
// the text's opening, on a line of its own, or right after a quoted key's
// colon, which is how a Stop-hook delivery records it; other when no
// person typed the row and the wake did not send it (a background task's
// notice, a hook or harness row, an unmatched system tag); owner
// otherwise — every typed row that is not the wake's, slash commands
// ("<command-name>") included. One reader of any harness transcript hands
// every turn-starting row's text here; the class it returns is the row's,
// and no reader keeps the text.
func WakeTurnClass(text string) string {
	t := unwrapDelivery(text)
	if t == "" {
		return Other
	}
	if startsWakeLine(t) {
		return Doorbell
	}
	// A Stop-hook delivery rides the harness's own hook-feedback envelope:
	// <task-notification><summary>Stop hook feedback</summary>
	// </task-notification><system-reminder>Stop hook blocking error from
	// command "<hook>": <the wake's line>. Only that envelope makes a wake
	// line count after the envelope's own prose; the wake's line follows
	// the command quote's colon at its fixed place. A prompt that only
	// QUOTES the wake's line inside its own prose (a transcript field
	// "example": : AMQ doorbell ...) is still the person's.
	if stopHookFeedback(text) && wakeLineAfterCommandColon(t) {
		return Doorbell
	}
	// A row the harness or a hook delivered in a wrapper and that held
	// no wake line is its notice: a finished task, a reminder, another
	// agent's mail. No person typed it and the wake did not send it.
	for _, open := range wrapperTags {
		if strings.HasPrefix(strings.TrimSpace(text), open) {
			return Other
		}
	}
	if strings.HasPrefix(t, "<command-name>") {
		// A slash command a person typed.
		return Owner
	}
	if strings.HasPrefix(t, "Caveat:") {
		// Claude Code's command caveats: the harness wrote them.
		return Other
	}
	if strings.HasPrefix(t, "#") || strings.HasPrefix(t, "<environment_context>") {
		// Codex's own injected rows are known fixed texts: the AGENTS
		// instructions row and the environment context row. Any other
		// "#" text is a person's Markdown heading: owner.
		for _, open := range codexInjected {
			if strings.HasPrefix(t, open) {
				return Other
			}
		}
	}
	return Owner
}

// codexInjected are the fixed openings of the rows Codex's CLI writes
// itself. A "#" or "<environment_context>" row that matches none is a
// typed prompt.
var codexInjected = []string{
	"# AGENTS.md instructions for ",
	"<environment_context>",
}

// ClaudeRewakeRingExit is the wait hook's ring result. The installed hook
// maps this code to 2 without treating an AMQ usage error as a ring.
const ClaudeRewakeRingExit = 10

// ClaudeRewakeSupport describes a Claude Code session that keeps a wait
// hook in the background. Terminal sessions require the seat to opt in.
type ClaudeRewakeSupport struct {
	MinVersion string
	OptIn      bool
}

// ClaudeRewakeEntrypoints names the verified background hosts from Claude
// Code's own session record. On other hosts the hook exits immediately.
var ClaudeRewakeEntrypoints = map[string]ClaudeRewakeSupport{
	"claude-desktop": {MinVersion: "2.1.321"},
	"cli":            {MinVersion: "2.1.330", OptIn: true},
}

// ResumeSyntax is how a harness's argv asks to resume a conversation.
type ResumeSyntax uint8

const (
	ResumeSyntaxFlags ResumeSyntax = iota
	ResumeSyntaxCodex
	ResumeSyntaxCursor
)

// NamingMode is how coop exec can name the spawned harness session.
type NamingMode int

const (
	NamingOff NamingMode = iota
	// NamingArgv: a --name argument before the harness's own arguments.
	NamingArgv
	// NamingTUI: a rename command typed into the running TUI.
	NamingTUI
	// NamingUnknown: no known way to name the session.
	NamingUnknown
)

// Wake typing modes, the same values amq wake --inject-mode accepts.
const (
	WakeInjectRaw   = "raw"
	WakeInjectPaste = "paste"
)

// Facts is everything AMQ relies on about one harness.
type Facts struct {
	Name   string
	Naming NamingMode
	Resume ResumeSyntax
	// WakeInjectMode is how a wake types into the harness when nobody chose
	// a mode. Claude Code's and Codex's Ink input coalesces the Enter with a
	// bracketed-paste end and drops it, so they get raw.
	WakeInjectMode string
	// AlternateScreen: the harness owns the terminal screen, so a wake keeps
	// plain diagnostics and attention text off it.
	AlternateScreen bool
	// SubmitPrelude is typed between a raw notification and its Enter.
	// codex-tui maps a raw LF to Ctrl-J, which flushes paste-burst state so
	// the later CR submits.
	SubmitPrelude string
	// PasteSubmitDelay is the least quiet time between a pasted notification
	// and its submit Enter; zero keeps the generic spacing. Cursor's composer
	// types an Enter that follows a paste too closely as a newline, and when
	// text and Enter arrive as one burst it runs the turn without clearing
	// the composer.
	PasteSubmitDelay time.Duration
}

var known = map[string]Facts{
	Claude:   {Name: Claude, Naming: NamingArgv, Resume: ResumeSyntaxFlags, WakeInjectMode: WakeInjectRaw, AlternateScreen: true},
	Codex:    {Name: Codex, Naming: NamingTUI, Resume: ResumeSyntaxCodex, WakeInjectMode: WakeInjectRaw, AlternateScreen: true, SubmitPrelude: "\n"},
	Cursor:   {Name: Cursor, Naming: NamingTUI, Resume: ResumeSyntaxCursor, WakeInjectMode: WakeInjectPaste, PasteSubmitDelay: 500 * time.Millisecond},
	Grok:     {Name: Grok, Naming: NamingUnknown, Resume: ResumeSyntaxFlags, WakeInjectMode: WakeInjectPaste},
	Pi:       {Name: Pi, Naming: NamingArgv, Resume: ResumeSyntaxFlags, WakeInjectMode: WakeInjectPaste},
	Agy:      {Name: Agy, Naming: NamingUnknown, Resume: ResumeSyntaxFlags, WakeInjectMode: WakeInjectPaste},
	OpenCode: {Name: OpenCode, Naming: NamingUnknown, Resume: ResumeSyntaxFlags, WakeInjectMode: WakeInjectPaste},
}

// generic is the behavior for Other: paste typing, plain output, no prelude.
var generic = Facts{Name: Other, Naming: NamingUnknown, Resume: ResumeSyntaxFlags, WakeInjectMode: WakeInjectPaste}

// executables maps each recognized executable basename to its harness name.
// A harness name is not an executable unless listed: Cursor's CLI is "agent",
// with "cursor-agent" as its legacy executable, and "cursor" is its desktop
// app, not a harness binary.
var executables = map[string]string{
	"claude":       Claude,
	"codex":        Codex,
	"agent":        Cursor,
	"cursor-agent": Cursor,
	"grok":         Grok,
	"pi":           Pi,
	"agy":          Agy,
	"opencode":     OpenCode,
}

// ForExecutable returns the facts for an executable path or basename, with
// case and a trailing .exe ignored. ok is false for a program not in the
// table, which gets the generic Other facts.
func ForExecutable(executable string) (Facts, bool) {
	base := executableName(executable)
	name, ok := executables[base]
	if !ok {
		return generic, false
	}
	return known[name], true
}

// Lookup returns the facts for a stable harness name, as a wake receives it
// with --harness. An unknown name gets the generic Other facts.
func Lookup(name string) Facts {
	if facts, ok := known[name]; ok {
		return facts
	}
	return generic
}

// acpHost is the amq-acp companion, whose host subcommand serves another
// harness over ACP: amq-acp host [--cwd dir] [--check] [--protocol p] [--] agent ...
const acpHost = "amq-acp"

// Invocation is what one argv runs: the harness that does the work and the
// wrapper executable in front of it, if any.
type Invocation struct {
	UserAlias string
	Harness   string
	Wrapper   string
	Launch    *agentidentity.LaunchFacts
}

// ResolveInvocation names the harness behind executable and its arguments.
// It understands only the supported wrapper grammars (amq-acp host); any
// other wrapper form names the harness Other rather than searching argument
// text for a recognizable name. The terminal behavior of a wrapped
// invocation is the wrapper's, which ForExecutable reports.
func ResolveInvocation(executable string, args []string) Invocation {
	if executableName(executable) != acpHost {
		facts, _ := ForExecutable(executable)
		return Invocation{Harness: facts.Name}
	}
	inv := Invocation{Harness: Other, Wrapper: acpHost}
	if len(args) == 0 || args[0] != "host" {
		return inv
	}
	for i := 1; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			if i+1 < len(args) {
				facts, _ := ForExecutable(args[i+1])
				inv.Harness = facts.Name
			}
			return inv
		case arg == "--cwd" || arg == "-cwd" || arg == "--protocol" || arg == "-protocol":
			i++
		case strings.HasPrefix(arg, "-"):
		default:
			facts, _ := ForExecutable(arg)
			inv.Harness = facts.Name
			return inv
		}
	}
	return inv
}

// WrapperName is the recorded name of a wrapper executable: its basename
// with case and .exe ignored, or Other when that is not a plain name.
func WrapperName(executable string) string {
	name := executableName(executable)
	if name == "" || strings.HasPrefix(name, "-") || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789_-") != "" {
		return Other
	}
	return name
}

func executableName(executable string) string {
	return strings.TrimSuffix(strings.ToLower(filepath.Base(executable)), ".exe")
}

// ClaudeConfigDir is the directory where Claude Code reads the user's
// settings.json and keeps its sessions, projects, tasks and teams:
// $CLAUDE_CONFIG_DIR when set, else home/.claude.
func ClaudeConfigDir(home string) string {
	if dir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); dir != "" {
		return dir
	}
	return filepath.Join(home, ".claude")
}

// UserClaudeConfigDir is ClaudeConfigDir for this process's user:
// $CLAUDE_CONFIG_DIR when set, even when the home cannot be resolved, else
// ~/.claude.
func UserClaudeConfigDir() (string, error) {
	return userDir("CLAUDE_CONFIG_DIR", ClaudeConfigDir)
}

// UserCodexHome is CodexHome for this process's user: $CODEX_HOME when
// set, even when the home cannot be resolved, else ~/.codex.
func UserCodexHome() (string, error) {
	if dir := os.Getenv("CODEX_HOME"); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return CodexHome(home), nil
}

func userDir(env string, under func(home string) string) (string, error) {
	if dir := strings.TrimSpace(os.Getenv(env)); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return under(home), nil
}

// CodexHome is the directory where Codex reads hooks.json and config.toml
// and keeps its daemon socket: a nonempty $CODEX_HOME taken literally, as
// Codex reads it (whitespace is part of the path), else home/.codex.
func CodexHome(home string) string {
	if dir := os.Getenv("CODEX_HOME"); dir != "" {
		return dir
	}
	return filepath.Join(home, ".codex")
}

// AgyAppDataDir is the directory where agy keeps its brain transcripts and
// conversation state: $ANTIGRAVITY_APP_DATA_DIR when set, else
// home/.gemini/antigravity-cli.
func AgyAppDataDir(home string) string {
	if dir := strings.TrimSpace(os.Getenv("ANTIGRAVITY_APP_DATA_DIR")); dir != "" {
		return dir
	}
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

// UserAgyAppDataDir is AgyAppDataDir for this process's user:
// $ANTIGRAVITY_APP_DATA_DIR when set, even when the home cannot be resolved,
// else ~/.gemini/antigravity-cli.
func UserAgyAppDataDir() (string, error) {
	return userDir("ANTIGRAVITY_APP_DATA_DIR", AgyAppDataDir)
}
