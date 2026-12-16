package claude

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
)

// PermissionRequest hook. Claude Code runs it for every tool permission
// dialog, in the CLI, the desktop app and the IDE, alongside the dialog it
// shows. It mirrors the dialog into the dialogs directory of the binding that
// serves the session, else of the session's own session record, so the Buzz
// agent posts it in the session's own channel. Then it waits for the first answer: the owner's in Buzz, or the
// terminal's. A Buzz answer prints the decision; a terminal answer ends the
// hook with no output, so the terminal's choice stands. On any error it
// exits with no output and the terminal dialog decides. It never exits 2
// (not honored for this event). It reads no PATH and needs no AM_*: an
// app-launched session has neither.

// permissionHookMarker is the settings.json ownership signal of the
// PermissionRequest entry, distinct from the Stop hook's.
const permissionHookMarker = "AMQ_APPROVAL_HOOK=1 "

// permissionHookType is the hook event name in settings.json.
const permissionHookType = "PermissionRequest"

// A gate ask forces Claude's ordinary prompt, which then follows the
// PermissionRequest hook below and the owner's terminal decision.
const (
	gateHookMarker      = "AMQ_GATE_HOOK=1 "
	gateHookType        = "PreToolUse"
	gatePostHookType    = "PostToolUse"
	gateFailureHookType = "PostToolUseFailure"
	gateDeniedHookType  = "PermissionDenied"
)

// harnessClaude names the harness in the request.
const harnessClaude = "claude"

// maxDialogText bounds the dialog body Buzz shows, in bytes cut on a UTF-8
// boundary; the options still apply to the whole call the terminal shows.
const maxDialogText = 3500

// permissionInput is the subset of the PermissionRequest stdin the hook
// reads.
type permissionInput struct {
	SessionID      string            `json:"session_id"`
	Cwd            string            `json:"cwd"`
	TranscriptPath string            `json:"transcript_path"`
	HookEventName  string            `json:"hook_event_name"`
	ToolName       string            `json:"tool_name"`
	ToolUseID      string            `json:"tool_use_id"`
	ToolInput      json.RawMessage   `json:"tool_input"`
	IsInterrupt    bool              `json:"is_interrupt"`
	PermissionMode string            `json:"permission_mode"`
	Suggestions    []json.RawMessage `json:"permission_suggestions"`
	// AgentID names the subagent whose call asks; absent on the main
	// thread. A subagent's calls and results are only in its own
	// transcript.
	AgentID             string `json:"agent_id"`
	AgentTranscriptPath string `json:"agent_transcript_path"`
}

// callTranscript is the transcript that records the asking call and its
// result: the session's for the main thread, else the subagent's own.
func (in permissionInput) callTranscript() (string, error) {
	switch {
	case in.AgentID == "":
		return in.TranscriptPath, nil
	case in.AgentTranscriptPath != "":
		return in.AgentTranscriptPath, nil
	}
	return SubagentTranscript(in.TranscriptPath, in.SessionID, in.AgentID)
}

// syntheticModel is the model of an assistant line Claude Code writes
// itself, such as an API error; it can land while a dialog shows.
const syntheticModel = "<synthetic>"

// Option values the hook applies.
const (
	valueAllow        = "allow"
	valueAllowSession = "allow_session"
	valueDeny         = "deny"
	valueAnswer       = "answer"

	toolAskUserQuestion = "AskUserQuestion"
	toolExitPlanMode    = "ExitPlanMode"
)

// Seat is the session a dialog comes from, as the hook found it.
type Seat struct {
	Root, Handle string // AM_ROOT and AM_ME; empty outside AMQ
	Session      string // the hook's session_id
	// Holder is the Claude process the hook runs under (claudeAncestor);
	// zero when none was found.
	Holder launch.HolderIdentity
	Cwd    string // the hook's cwd, for a session with no registry entry
	// Transcript is the hook's transcript_path when it is absolute; "" else.
	Transcript string
}

// Binder writes the binding of a seat that no binding serves, as /amq-remote
// writes it, and returns its name. It refuses a session whose owner turned
// it off.
type Binder func(Seat) (string, error)

// permissionHook holds the hook's clock and pacing, so tests can drive it,
// and the writer of a new binding. It ends when Buzz or the terminal
// answers, when done closes, when the process that started it is gone
// (parentGone), when the asking subagent's meta records that it ended after
// the dialog opened, at backgroundAgentTimeout for a subagent its meta marks
// background, or at the installed timeout, which Claude enforces too. It
// polls every poll, doubling the wait after each poll up to maxPoll (zero:
// no growth), so a dialog nobody answers costs little.
type permissionHook struct {
	now           func() time.Time
	poll          time.Duration
	maxPoll       time.Duration
	parentGone    func() bool // nil: no parent check
	bind          Binder      // nil: a session no binding serves answers in the terminal
	openDialog    func(string, dialog.Request) error
	resolveDialog func(dialog.Resolved) (bool, error)
}

func (h permissionHook) open(dir string, req dialog.Request) error {
	if h.openDialog != nil {
		return h.openDialog(dir, req)
	}
	return dialog.Open(dir, req)
}

func (h permissionHook) resolveOutcome(dir string, resolved dialog.Resolved) (bool, error) {
	if h.resolveDialog != nil {
		return h.resolveDialog(resolved)
	}
	return dialog.Resolve(dir, resolved)
}

// RunPermissionHook is the hook body. done closes when the process gets
// TERM, INT or HUP: Claude sends TERM when the terminal rejects and at the
// configured timeout. bind writes the binding of a session no binding
// serves. It always returns 0.
func RunPermissionHook(stdin io.Reader, stdout io.Writer, done <-chan struct{}, bind Binder) int {
	h := permissionHook{now: time.Now, poll: 250 * time.Millisecond, maxPoll: 2 * time.Second, parentGone: parentWatch(), bind: bind}
	return h.run(stdin, stdout, done)
}

// backgroundAgentTimeout is the hook's own deadline for a dialog a
// background subagent raises: no one may be at a terminal for it, and
// Claude Code ends no hook when it stops such an agent. The terminal dialog
// still decides after it.
const backgroundAgentTimeout = time.Hour

// subagentMeta is what the hook reads from the agent-<id>.meta.json Claude
// Code writes beside a subagent's transcript. An Agent-tool subagent's meta
// is rewritten with finished or stoppedByUser when it ends; an in-process
// teammate's is written once at spawn and records no stop.
type subagentMeta struct {
	Finished      bool   `json:"finished"`
	StoppedByUser bool   `json:"stoppedByUser"`
	RequestShape  string `json:"requestShape"`
}

// ended reports that the agent finished or was stopped.
func (m subagentMeta) ended() bool {
	return m.Finished || m.StoppedByUser
}

// background reports an agent that runs while the owner works on: no one
// may be at a terminal for its dialog. A foreground agent's owner is.
func (m subagentMeta) background() bool {
	return m.RequestShape == "background"
}

// maxSubagentMetaBytes bounds the meta read; Claude writes a few hundred
// bytes.
const maxSubagentMetaBytes = 64 << 10

// readSubagentMeta reads the meta of agentID beside its transcript, only
// when the transcript is that agent's own (agent-<agentID>.jsonl). A missing,
// unreadable or unparsable file reads as not ok.
func readSubagentMeta(transcript, agentID string) (subagentMeta, bool) {
	stem := "agent-" + agentID
	if !transcriptNameRe.MatchString(agentID) || !filepath.IsAbs(transcript) || filepath.Base(transcript) != stem+".jsonl" {
		return subagentMeta{}, false
	}
	raw, err := readRegularBounded(filepath.Join(filepath.Dir(transcript), stem+".meta.json"), maxSubagentMetaBytes)
	if err != nil {
		return subagentMeta{}, false
	}
	var m subagentMeta
	if json.Unmarshal(raw, &m) != nil {
		return subagentMeta{}, false
	}
	return m, true
}

// parentWatch reports, on each call, whether the process that started the
// hook is gone: the hook was reparented, or that pid no longer runs. A
// Claude process killed without a signal (SIGKILL, a crash) sends the hook
// no TERM. A hook started already orphaned (ppid 1 or less) has no parent
// to watch: nil.
func parentWatch() func() bool {
	ppid := os.Getppid()
	if ppid <= 1 {
		return nil
	}
	return func() bool {
		if os.Getppid() != ppid {
			return true
		}
		alive, err := pidAlive(ppid)
		return err == nil && !alive
	}
}

func (h permissionHook) run(stdin io.Reader, stdout io.Writer, done <-chan struct{}) int {
	defer func() { _ = recover() }() // no decision, unconditionally
	raw, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if err != nil {
		return 0
	}
	var in permissionInput
	if json.Unmarshal(raw, &in) != nil || in.ToolName == "" {
		return 0
	}
	if in.HookEventName != "" && in.HookEventName != permissionHookType {
		return 0
	}
	name, err := h.dialogName(in)
	if err != nil {
		return 0
	}
	dir, err := dialog.DirFor(name)
	if err != nil {
		return 0
	}
	options, sessionRules := dialogOptions(in)
	asked, isQuestion, questionCount := question{}, false, 0
	if in.ToolName == toolAskUserQuestion {
		asked, questionCount, isQuestion = singleQuestion(in.ToolInput)
	}
	tool := in.ToolName
	kind := dialog.HistoryKindPermission
	if in.ToolName == toolAskUserQuestion {
		kind = dialog.HistoryKindQuestion
	}
	if in.ToolName == toolAskUserQuestion || in.ToolName == toolExitPlanMode {
		tool = ""
	}
	text, complete, truncated := dialogTextCut(in.ToolName, in.Cwd, in.ToolInput)
	if in.ToolName != "Bash" {
		// R6 starts narrow: only a Bash command's text is proven whole.
		complete = false
	}
	opened := h.now()
	req := dialog.Request{
		ID: dialog.NewID(), Harness: harnessClaude, Session: in.SessionID, Tool: tool,
		FreeText:      isQuestion,
		QuestionCount: questionCount,
		Truncated:     truncated,
		Kind:          kind,
		Text:          text, Complete: complete, Options: options,
		OpenedAt: opened.UTC(), PID: os.Getpid(),
		PromptID: dialog.ClaudePromptID(in.SessionID, in.AgentID, in.ToolName, in.ToolUseID),
	}
	// Claude signals no terminal approve: the transcript that records the
	// call is the proof, so the watch starts before the request is visible.
	watch := newToolWatch(in.callTranscript, in.AgentID != "", in.ToolName, in.ToolInput, in.ToolUseID)
	// A stop flag the asking subagent's meta already holds as the dialog
	// opens proves nothing about this dialog: only a later change to it does.
	var atOpen subagentMeta
	metaAtOpen := false
	if in.AgentID != "" && watch.found() {
		atOpen, metaAtOpen = readSubagentMeta(watch.path, in.AgentID)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "gate user home: %v\n", err)
		_ = writeDecision(stdout, valueDeny, nil, nil, "one-way approval state is unavailable")
		return 0
	}
	approval, err := openGateApproval(home, in, name, req, opened, func(req dialog.Request) error { return h.open(dir, req) })
	if approval == nil && err == nil {
		if err := h.open(dir, req); err != nil {
			return 0
		}
	}
	if err != nil {
		if phase, _, _, _, lookupErr := dialog.Lookup(dir, req.ID); lookupErr == nil && phase != dialog.PhaseResolved {
			_, _ = dialog.Resolve(dir, dialog.Resolved{ID: req.ID, Outcome: dialog.OutcomeExpired, Label: "approval could not be verified", By: dialog.ByTimeout, At: h.now().UTC()})
		}
		_, _ = fmt.Fprintf(os.Stderr, "gate permission: %v\n", err)
		reason := "one-way approval could not be verified"
		if approval != nil {
			_, _, reason = approval.deny(reason, h.now())
			approval.Close()
		}
		_ = writeDecision(stdout, valueDeny, nil, nil, reason)
		return 0
	}
	if approval != nil {
		defer approval.Close()
		// PermissionRequest omits tool_use_id. The unique pre-tool reservation
		// supplies the exact transcript identity for subsequent results.
		watch = newToolWatch(in.callTranscript, in.AgentID != "", in.ToolName, in.ToolInput, approval.identity.ToolCallID)
	}
	denyPending := func(reason string) {
		if approval != nil && !watch.completed {
			approval.deny(reason, h.now())
		}
	}
	deadline := opened.Add(permissionHookTimeout * time.Second)
	reason := "" // why the deadline expires, when it is not the installed timeout
	if approval != nil && approval.request.ExpiresAt.Before(deadline) {
		deadline = approval.request.ExpiresAt
		reason = "one-way approval expired"
	}
	wait := h.poll
	timer := time.NewTimer(wait)
	defer timer.Stop()
	resolve := func(outcome, label, by string) bool {
		won, err := h.resolveOutcome(dir, dialog.Resolved{ID: req.ID, Outcome: outcome, Label: label, By: by, At: h.now().UTC()})
		return won && err == nil
	}
	// answerBy carries the answer's own by into the resolution it becomes:
	// a link's answer resolves as by "link", an owner's from Buzz as
	// "buzz". A hand-written file with no by reads as Buzz.
	answerBy := func(a *dialog.Answer) string {
		if a != nil && a.By != "" {
			return a.By
		}
		return dialog.ByBuzz
	}
	// expire closes the dialog with no decision. why, when set, is the
	// resolution's label: Buzz shows "→ Expired: <why>".
	expire := func(why string) {
		resolve(dialog.OutcomeExpired, why, dialog.ByTimeout)
	}
	for {
		phase, _, a, resolved, _ := dialog.Lookup(dir, req.ID)
		if phase == dialog.PhaseResolved {
			if approval == nil {
				return 0
			}
			// A trusted owner callback is already resolved. This covers a
			// board writer or a hook that resumes after its peer answered;
			// ResolveOwner verifies the bound owner evidence again.
			if resolved.By != dialog.ByBuzz && resolved.By != dialog.ByBoard && resolved.By != dialog.ByLink {
				denyPending("owner dialog ended without a harness tool result")
				return 0
			}
			var opt dialog.Option
			matched := false
			if a != nil {
				if candidate, ok := chosen(options, a.Option); ok && candidate.Label == resolved.Label && candidate.Deny == (resolved.Outcome == dialog.OutcomeDenied) {
					opt, matched = candidate, true
				}
			} else {
				for _, candidate := range options {
					if candidate.Label == resolved.Label && candidate.Deny == (resolved.Outcome == dialog.OutcomeDenied) {
						opt, matched = candidate, true
						break
					}
				}
			}
			if !matched || resolved.Outcome != dialog.OutcomeAllowed && resolved.Outcome != dialog.OutcomeDenied {
				denyPending("owner dialog decision does not match the pending tool")
				return 0
			}
			handled, allowed, reason := approval.answer(opt, h.now())
			if handled {
				value := valueDeny
				if allowed {
					value = valueAllow
				}
				_ = writeDecision(stdout, value, sessionRules, nil, reason)
			}
			return 0
		}
		// A verified board writer records its answer before the final
		// resolution marker. A gated callback must not race that writer by
		// resolving the dialog itself or treating a partial answer as proof.
		if phase == dialog.PhaseAnswered && (approval == nil || a == nil || a.By != dialog.ByBoard) {
			opt, ok := chosen(options, a.Option)
			switch {
			case isQuestion && (ok || strings.TrimSpace(a.Text) != ""):
				answer := strings.TrimSpace(a.Text)
				if ok {
					answer = opt.Label
				}
				updated, err := answeredInput(in.ToolInput, asked, answer)
				if err != nil {
					_ = dialog.RejectAnswer(dir, req.ID)
					break
				}
				if resolve(dialog.OutcomeAnswered, answer, answerBy(a)) {
					_ = writeDecision(stdout, valueAllow, nil, updated, "")
				}
				return 0
			case !ok:
				// The answer fits no option: reject it, so the owner can
				// answer again, and keep waiting.
				_ = dialog.RejectAnswer(dir, req.ID)
			default:
				if approval != nil && !h.now().Before(approval.request.ExpiresAt) {
					expire("one-way approval expired")
					denyPending("one-way approval expired")
					_ = writeDecision(stdout, valueDeny, nil, nil, "one-way approval expired")
					return 0
				}
				outcome := dialog.OutcomeAllowed
				if opt.Deny {
					outcome = dialog.OutcomeDenied
				}
				if approval == nil {
					if resolve(outcome, opt.Label, answerBy(a)) {
						reason := ""
						if opt.Deny && answerBy(a) == dialog.ByBoard {
							reason = "Denied from owner board"
						}
						_ = writeDecision(stdout, opt.Value, sessionRules, nil, reason)
					}
					return 0
				}
				// The owner answer is proof, not the published outcome. The mirror
				// watches resolved/, so it cannot publish before the store decides.
				evidence := dialog.Resolved{ID: req.ID, Outcome: outcome, Label: opt.Label, By: answerBy(a), At: h.now().UTC()}
				won, err := dialog.RecordOwnerDecision(dir, evidence)
				if err != nil || !won {
					expire("owner decision could not be recorded")
					denyPending("owner decision could not be recorded")
					_ = writeDecision(stdout, valueDeny, nil, nil, "owner decision could not be recorded")
					return 0
				}
				handled, allowed, reason := approval.answer(opt, h.now())
				value, finalOutcome, finalLabel, finalBy := opt.Value, outcome, opt.Label, answerBy(a)
				if handled {
					value, finalOutcome, finalLabel = valueDeny, dialog.OutcomeDenied, reason
					if allowed {
						value, finalOutcome, finalLabel = valueAllow, dialog.OutcomeAllowed, opt.Label
					} else if approval.request.StatusAt(h.now()) == actiongate.Expired {
						finalOutcome, finalBy = dialog.OutcomeExpired, dialog.ByTimeout
					} else if opt.Deny {
						finalLabel = opt.Label
					}
				}
				if finalLabel == "" {
					finalLabel = opt.Label
				}
				final := dialog.Resolved{ID: req.ID, Outcome: finalOutcome, Label: finalLabel, By: finalBy, At: h.now().UTC()}
				won, err = h.resolveOutcome(dir, final)
				if err != nil {
					if phase, _, _, _, lookupErr := dialog.Lookup(dir, req.ID); lookupErr == nil && phase == dialog.PhaseResolved {
						won, err = true, nil
					}
				}
				if err != nil {
					approval.cancelExecution(h.now())
					_, _ = h.resolveOutcome(dir, dialog.Resolved{ID: req.ID, Outcome: dialog.OutcomeExpired,
						Label: "approval outcome could not be published", By: dialog.ByTimeout, At: h.now().UTC()})
					_ = writeDecision(stdout, valueDeny, nil, nil, "approval outcome could not be published")
					return 0
				}
				if !won {
					phase, _, _, existing, _ := dialog.Lookup(dir, req.ID)
					if allowed && (phase != dialog.PhaseResolved || existing == nil || existing.Outcome != dialog.OutcomeAllowed) {
						approval.cancelExecution(h.now())
						_ = writeDecision(stdout, valueDeny, nil, nil, "owner approval outcome is not allowed")
					}
					return 0
				}
				_ = writeDecision(stdout, value, sessionRules, nil, reason)
				return 0
			}
		}
		if watch.answered() {
			if approval != nil && watch.completed {
				approval.nativeResult(!watch.failed, h.now())
			}
			resolve(dialog.OutcomeTerminal, "", dialog.ByTerminal)
			return 0
		}
		// answered() already looked for the transcript on this tick.
		if in.AgentID != "" && watch.path != "" {
			if m, ok := readSubagentMeta(watch.path, in.AgentID); ok {
				if m.background() && opened.Add(backgroundAgentTimeout).Before(deadline) {
					deadline, reason = opened.Add(backgroundAgentTimeout), "no answer in 1 h (background agent)"
				}
				if m.ended() && metaAtOpen && !atOpen.ended() {
					expire("the asking agent ended")
					denyPending("owner dialog ended without a harness tool result")
					return 0
				}
			}
		}
		if h.parentGone != nil && h.parentGone() {
			expire("")
			denyPending("owner dialog ended without a harness tool result")
			return 0
		}
		if !h.now().Before(deadline) {
			expire(reason)
			denial := "one-way approval timed out; retry the tool"
			if reason == "one-way approval expired" {
				denial = reason
			}
			denyPending(denial)
			return 0
		}
		select {
		case <-done:
			resolve(dialog.OutcomeTerminal, "", dialog.ByTerminal)
			denyPending("owner dialog closed without a harness tool result")
			return 0
		case <-timer.C:
		}
		if wait < h.maxPoll {
			wait = min(2*wait, h.maxPoll)
		}
		timer.Reset(wait)
	}
}

// dialogName is where the dialog opens, in order: the binding that serves
// the session (its AMQ handle or its session id); a binding, not proven
// ended, held by exactly the Claude process the hook runs under, as it is
// (a session after /clear keeps the binding attach made); else a binding
// bind writes now, so the machine agent gives the session a channel. With
// none, "" and the terminal decides.
func (h permissionHook) dialogName(in permissionInput) (string, error) {
	seat := Seat{Root: os.Getenv(sessionpin.EnvRoot), Handle: os.Getenv(sessionpin.EnvMe), Session: in.SessionID, Cwd: in.Cwd}
	if filepath.IsAbs(in.TranscriptPath) {
		seat.Transcript = filepath.Clean(in.TranscriptPath)
	}
	name, err := dialog.FindBinding(seat.Root, seat.Handle, seat.Session)
	if err != nil || name != "" {
		return name, err
	}
	seat.Holder = claudeAncestor(hookAncestors(), seat.Session)
	if seat.Holder.PID > 0 {
		if name, err := heldBinding(seat.Holder); err != nil || name != "" {
			return name, err
		}
	}
	if h.bind == nil {
		return "", errors.New("no binding writer")
	}
	return h.bind(seat)
}

// heldBinding is the binding, not proven ended, whose recorded holder is
// exactly holder; "" when none is.
func heldBinding(holder launch.HolderIdentity) (string, error) {
	all, err := binding.List()
	if errors.Is(err, binding.ErrNone) || errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	for _, b := range all {
		if b.Holder != holder {
			continue
		}
		if state, _ := b.Liveness(); state != binding.Ended {
			return b.Name, nil
		}
	}
	return "", nil
}

// ancestor is one process the hook runs under, as hookAncestors read it.
type ancestor struct {
	holder launch.HolderIdentity // the identity the process walk verified
	reg    *Session              // its session registry entry; nil when it has none
	exe    string                // its executable; "" when it cannot be read
}

// hookAncestors reads the processes the hook runs under, nearest first: each
// one's session registry entry and executable.
func hookAncestors() []ancestor {
	var out []ancestor
	for _, h := range launch.Ancestors() {
		a := ancestor{holder: h}
		if s, err := SessionForPID(h.PID); err == nil {
			a.reg = &s
		}
		a.exe, _ = launch.ProcessExecutable(h.PID)
		out = append(out, a)
	}
	return out
}

// claudeAncestor is the Claude process among procs: the one whose session
// registry entry names session, else the nearest that is a Claude process
// at all, by a registry entry (Claude may not have rewritten it yet after
// /clear) or by its executable (a session that writes no entry: a child
// session, the desktop app). Nearest wins, so a child session is never
// taken for the Claude process it runs under. Zero when none is.
func claudeAncestor(procs []ancestor, session string) launch.HolderIdentity {
	for _, p := range procs {
		if p.reg != nil && p.reg.ID == session {
			return p.holder
		}
	}
	for _, p := range procs {
		if p.reg != nil || claudeExecutable(p.exe) {
			return p.holder
		}
	}
	return launch.HolderIdentity{}
}

// claudeExecutable reports whether path is a Claude Code executable: one
// named claude (the desktop app's .../claude.app/Contents/MacOS/claude, a
// Homebrew or npm install), or a version file of the native installer,
// .../claude/versions/<version>.
func claudeExecutable(path string) bool {
	if path == "" {
		return false
	}
	dir := filepath.Dir(path)
	return filepath.Base(path) == harnessClaude || filepath.Base(dir) == "versions" && filepath.Base(filepath.Dir(dir)) == harnessClaude
}

// question is the one single-select question of an AskUserQuestion call:
// the shape Buzz can answer with one choice or the owner's own text.
type question struct {
	Text    string
	Options []questionOption
}

type questionOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

// askedQuestions are the questions of an AskUserQuestion input.
type askedQuestions struct {
	Questions []struct {
		Question    string           `json:"question"`
		MultiSelect bool             `json:"multiSelect"`
		Options     []questionOption `json:"options"`
	} `json:"questions"`
}

// singleQuestion returns the question of input when it is exactly one
// single-select question with a text and at least two options whose labels
// are not empty and differ.
func singleQuestion(input json.RawMessage) (question, int, bool) {
	var in askedQuestions
	if json.Unmarshal(input, &in) != nil {
		return question{}, 0, false
	}
	count := len(in.Questions)
	if count != 1 {
		return question{}, count, false
	}
	q := in.Questions[0]
	if q.MultiSelect || strings.TrimSpace(q.Question) == "" || len(q.Options) < 2 {
		return question{}, count, false
	}
	seen := map[string]bool{}
	for _, o := range q.Options {
		if strings.TrimSpace(o.Label) == "" || seen[o.Label] {
			return question{}, count, false
		}
		seen[o.Label] = true
	}
	return question{Text: q.Question, Options: q.Options}, count, true
}

// answeredInput is input with the answer to q: the form Claude Code takes
// as the tool's updated input.
func answeredInput(input json.RawMessage, q question, answer string) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(input, &fields); err != nil {
		return nil, err
	}
	answers, err := json.Marshal(map[string]string{q.Text: answer})
	if err != nil {
		return nil, err
	}
	fields["answers"] = answers
	return json.Marshal(fields)
}

// dialogOptions are the choices Buzz offers, numbered as shown, and the
// permission updates "Allow this session" applies. Claude offers it when
// the dialog suggests updates (each echoed with destination session), and
// for an edit tool without suggestions (accept edits for the session). Its
// label says the scope in short (sessionScope). A single-select question
// offers its own choices; any other question and a plan offer none, so Buzz
// sends the owner to the terminal.
func dialogOptions(in permissionInput) ([]dialog.Option, []json.RawMessage) {
	// A question or a plan needs its answer in the decision, which an
	// allow or a deny cannot carry.
	switch in.ToolName {
	case toolAskUserQuestion:
		q, _, ok := singleQuestion(in.ToolInput)
		if !ok {
			return nil, nil
		}
		opts := make([]dialog.Option, len(q.Options))
		for i, o := range q.Options {
			opts[i] = dialog.Option{N: i + 1, Label: o.Label, Value: valueAnswer}
		}
		return opts, nil
	case toolExitPlanMode:
		return nil, nil
	}
	opts := []dialog.Option{{N: 1, Label: "Allow once", Value: valueAllow, Scope: dialog.ScopeOnce}}
	var rules []json.RawMessage
	for _, s := range in.Suggestions {
		if r, ok := sessionScoped(s); ok {
			rules = append(rules, r)
		}
	}
	if len(rules) == 0 && editTool(in.ToolName) {
		rules = []json.RawMessage{json.RawMessage(`{"type":"setMode","mode":"acceptEdits","destination":"session"}`)}
	}
	if len(rules) > 0 {
		opts = append(opts, dialog.Option{N: 2, Label: sessionScope(rules), Value: valueAllowSession, Scope: dialog.ScopeSession})
	}
	return append(opts, dialog.Option{N: len(opts) + 1, Label: "Deny", Value: valueDeny, Deny: true, Scope: dialog.ScopeOnce}), rules
}

// sessionScope is the label of "Allow this session" with what it allows,
// each path as Claude gives it with only the home directory shortened to ~:
// "Allow this session: Bash(rm:*)", "Allow edits in ~/proj this session",
// "Stop allowing edits in ~/proj this session", "Accept edits this session".
func sessionScope(rules []json.RawMessage) string {
	home, _ := os.UserHomeDir()
	var parts, ruleParts []string
	for _, raw := range rules {
		var r struct {
			Type  string `json:"type"`
			Mode  string `json:"mode"`
			Rules []struct {
				ToolName    string `json:"toolName"`
				RuleContent string `json:"ruleContent"`
			} `json:"rules"`
			Directories []string `json:"directories"`
		}
		if json.Unmarshal(raw, &r) != nil {
			continue
		}
		dirs := make([]string, len(r.Directories))
		for i, d := range r.Directories {
			dirs[i] = homeShort(d, home)
		}
		switch r.Type {
		case "setMode":
			if r.Mode == "acceptEdits" {
				parts = append(parts, "Accept edits this session")
			} else if r.Mode != "" {
				parts = append(parts, "Use "+r.Mode+" mode this session")
			}
		case "addDirectories":
			if len(dirs) > 0 {
				parts = append(parts, "Allow edits in "+strings.Join(dirs, ", ")+" this session")
			}
		case "removeDirectories":
			if len(dirs) > 0 {
				parts = append(parts, "Stop allowing edits in "+strings.Join(dirs, ", ")+" this session")
			}
		default:
			for _, rule := range r.Rules {
				if rule.RuleContent == "" {
					ruleParts = append(ruleParts, rule.ToolName)
				} else {
					ruleParts = append(ruleParts, rule.ToolName+"("+homeShort(rule.RuleContent, home)+")")
				}
			}
		}
	}
	if len(ruleParts) > 0 {
		parts = append([]string{"Allow this session: " + strings.Join(ruleParts, ", ")}, parts...)
	}
	if len(parts) == 0 {
		return "Allow this session"
	}
	return truncateRunes(gate.Redact(strings.Join(parts, "; ")), maxOptionLabel)
}

// maxOptionLabel bounds an option label.
const maxOptionLabel = 200

// homeShort writes the home directory as ~ where a path token starts with
// it, also in Claude's "//<absolute path>" rule form: "//Users/me/notes/**"
// is "~/notes/**". A token starts at the start of s or after a space, '(',
// '=', ':' or a quote, and the home directory must end at '/' or at the end
// of s; a path that only contains it stays as it is. Both conditions are
// read in s as given, so a replacement never makes a new token start.
func homeShort(s, home string) string {
	if home == "" || home == string(filepath.Separator) {
		return s
	}
	home = filepath.Clean(home)
	var b strings.Builder
	done := 0 // s[:done] is written
	for from := 0; ; {
		i := strings.Index(s[from:], home)
		if i < 0 {
			b.WriteString(s[done:])
			return b.String()
		}
		start, end := from+i, from+i+len(home)
		if start > 0 && s[start-1] == '/' {
			start-- // the "//" rule form
		}
		if (start == 0 || strings.ContainsRune(" (=:'\"", rune(s[start-1]))) && (end == len(s) || s[end] == '/') {
			b.WriteString(s[done:start] + "~")
			done = end
		}
		from = end
	}
}

func editTool(name string) bool {
	switch name {
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		return true
	}
	return false
}

// sessionScoped is a permission suggestion with its destination set to
// session, so an allow from Buzz never writes a settings file.
func sessionScoped(raw json.RawMessage) (json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || len(m) == 0 {
		return nil, false
	}
	m["destination"] = json.RawMessage(`"session"`)
	out, err := json.Marshal(m)
	return out, err == nil
}

func chosen(options []dialog.Option, n int) (dialog.Option, bool) {
	for _, o := range options {
		if o.N == n {
			return o, true
		}
	}
	return dialog.Option{}, false
}

// dialogText renders the call as the terminal dialog shows it: the command,
// the edit as a diff, the file, the URL, or the input as JSON. Complete is
// true only where the rendered text is everything the terminal shows for the
// decision and can never be cut. The one complete shape is Bash (ruling
// 2026-11-23): its input is exactly command and an optional description —
// keys matched case-sensitively and never duplicated — and every Bash dialog
// shows the harness's working directory when the hook gives one; only the
// complete mark stays strict.
func dialogText(tool string, cwd string, input json.RawMessage) (text string, complete bool) {
	text, complete, _ = dialogTextCut(tool, cwd, input)
	return text, complete
}

func dialogTextCut(tool string, cwd string, input json.RawMessage) (text string, complete bool, truncated bool) {
	var in struct {
		Command      string `json:"command"`
		Description  string `json:"description"`
		FilePath     string `json:"file_path"`
		OldString    string `json:"old_string"`
		NewString    string `json:"new_string"`
		ReplaceAll   bool   `json:"replace_all"`
		Content      string `json:"content"`
		NotebookPath string `json:"notebook_path"`
		CellID       string `json:"cell_id"`
		EditMode     string `json:"edit_mode"`
		NewSource    string `json:"new_source"`
		URL          string `json:"url"`
		Prompt       string `json:"prompt"`
		Plan         string `json:"plan"`
		Edits        []struct {
			OldString  string `json:"old_string"`
			NewString  string `json:"new_string"`
			ReplaceAll bool   `json:"replace_all"`
		} `json:"edits"`
	}
	_ = json.Unmarshal(input, &in) // the shared renderer renders what it knows
	var b strings.Builder
	switch {
	case tool == "Bash" && in.Command != "":
		// The one complete shape (ruling 2026-11-23, tightened 2026-11-24):
		// the Bash tool input is exactly command and an optional
		// description — unknown, case-variant and duplicated keys refused —
		// and the text is built from every field of that struct. An Edit's
		// file_path on a Bash decision, a timeout, a background flag: none
		// of that decodes here, so the dialog stays machine-answered. The
		// working directory line shows on every Bash dialog; only the
		// complete mark stays strict.
		var bash struct {
			Command     string `json:"command"`
			Description string `json:"description"`
		}
		bashDec := json.NewDecoder(bytes.NewReader(input))
		bashDec.DisallowUnknownFields()
		if bashDec.Decode(&bash) == nil && strictBashKeys(input) && strings.TrimSpace(bash.Command) != "" {
			b.WriteString("$ " + gate.Redact(bash.Command))
			if bash.Description != "" {
				b.WriteString("\n(" + gate.Redact(bash.Description) + ")")
			}
			complete = true
		} else {
			b.WriteString("$ " + gate.Redact(in.Command))
			if in.Description != "" {
				b.WriteString("\n(" + gate.Redact(in.Description) + ")")
			}
		}
		if cwd != "" {
			b.WriteString("\nin " + cwd)
		}
	case tool == "Edit" && in.FilePath != "":
		b.WriteString(in.FilePath + "\n")
		writeDiff(&b, in.OldString, in.NewString, in.ReplaceAll)
	case tool == "MultiEdit" && in.FilePath != "":
		b.WriteString(in.FilePath + "\n")
		for _, e := range in.Edits {
			writeDiff(&b, e.OldString, e.NewString, e.ReplaceAll)
		}
	case tool == "Write" && in.FilePath != "":
		b.WriteString(in.FilePath + "\n" + in.Content)
	case tool == "NotebookEdit" && in.NotebookPath != "":
		b.WriteString(in.NotebookPath)
		if in.CellID != "" {
			b.WriteString(" cell " + in.CellID)
		}
		if in.EditMode != "" {
			b.WriteString(" (" + in.EditMode + ")")
		}
		b.WriteString("\n" + in.NewSource)
	case tool == "WebFetch" && in.URL != "":
		b.WriteString(gate.Redact(in.URL))
		if in.Prompt != "" {
			b.WriteString("\n" + gate.Redact(in.Prompt))
		}
	case tool == toolAskUserQuestion:
		var in askedQuestions
		_ = json.Unmarshal(input, &in)
		for i, q := range in.Questions {
			if i > 0 {
				b.WriteString("\n\n")
			}
			b.WriteString(q.Question + "\n")
			for _, o := range q.Options {
				if o.Description != "" {
					b.WriteString("- " + o.Label + ": " + o.Description + "\n")
				}
			}
			if q.MultiSelect {
				b.WriteString("(more than one choice)\n")
			}
		}
	case tool == toolExitPlanMode && in.Plan != "":
		b.WriteString(in.Plan)
	default:
		if rest, ok := strings.CutPrefix(tool, "mcp__"); ok {
			if server, name, ok := strings.Cut(rest, "__"); ok {
				b.WriteString(server + "/" + name + "\n")
			}
		}
		b.WriteString(gate.DisplayToolInput(input))
	}
	raw := b.String()
	text = strings.TrimRight(raw, "\n")
	if t, cut := protocol.TruncateText(text, maxDialogText); cut {
		text = t + "\n… full text in the terminal"
		complete, truncated = false, true
	}
	// A qualifying shape keeps the exact rendered text: trimming a trailing
	// newline changes the command (or a cwd that ends in one), and a text
	// that differs from what was marked is not the whole decision.
	if complete && text != raw {
		complete = false
	}
	return text, complete, truncated
}

// strictBashKeys reports whether input is one JSON object whose keys are
// exactly "command" and, at most once, "description" — matched
// case-sensitively and never duplicated. The plain decoder matches keys
// case-insensitively and keeps the last of duplicates, so without this walk
// a text built from the decoded struct may not be the command that runs.
func strictBashKeys(input json.RawMessage) bool {
	dec := json.NewDecoder(bytes.NewReader(input))
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return false
	}
	command, description := 0, 0
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		key, ok := tok.(string)
		if !ok {
			return false
		}
		switch key {
		case "command":
			command++
		case "description":
			description++
		default:
			return false
		}
		// Skip the value.
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return false
		}
	}
	if _, err := dec.Token(); err != nil { // the closing brace
		return false
	}
	if _, err := dec.Token(); err != io.EOF { // and nothing after it
		return false
	}
	return command == 1 && description <= 1
}

// writeDiff writes old and new as removed and added lines.
func writeDiff(b *strings.Builder, old, new string, all bool) {
	if all {
		b.WriteString("(every occurrence)\n")
	}
	for _, l := range strings.Split(old, "\n") {
		b.WriteString("- " + l + "\n")
	}
	for _, l := range strings.Split(new, "\n") {
		b.WriteString("+ " + l + "\n")
	}
}

// truncateRunes cuts s to at most n runes, saying where the rest is.
func truncateRunes(s string, n int) string {
	s = strings.TrimRight(s, "\n")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "\n… full text in the terminal"
}

// writeDecision prints the hook's decision: allow (with the session updates for valueAllowSession,
// or with the tool's updated input for an answered question), or deny with
// a message and no interrupt, so the turn continues.
func writeDecision(stdout io.Writer, value string, sessionRules []json.RawMessage, updatedInput json.RawMessage, reason string) error {
	type decision struct {
		Behavior           string            `json:"behavior"`
		Message            string            `json:"message,omitempty"`
		UpdatedInput       json.RawMessage   `json:"updatedInput,omitempty"`
		UpdatedPermissions []json.RawMessage `json:"updatedPermissions,omitempty"`
	}
	var out struct {
		HookSpecificOutput struct {
			HookEventName string   `json:"hookEventName"`
			Decision      decision `json:"decision"`
		} `json:"hookSpecificOutput"`
	}
	out.HookSpecificOutput.HookEventName = permissionHookType
	switch value {
	case valueAllow:
		out.HookSpecificOutput.Decision = decision{Behavior: "allow", UpdatedInput: updatedInput}
	case valueAllowSession:
		out.HookSpecificOutput.Decision = decision{Behavior: "allow", UpdatedPermissions: sessionRules}
	default:
		if reason == "" {
			reason = "Denied from Buzz"
		}
		out.HookSpecificOutput.Decision = decision{Behavior: "deny", Message: reason}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	n, err := stdout.Write(raw)
	if err == nil && n != len(raw) {
		err = io.ErrShortWrite
	}
	if f, ok := stdout.(interface{ Flush() error }); ok && err == nil {
		err = f.Flush()
	}
	return err
}

// toolWatch follows the transcript of the chain that asks (the main thread,
// or a subagent in its own transcript) for proof that the dialog is gone:
//   - the call's tool_result: with a tool_use_id, the exact result. Without
//     one, a tool_use of the chain with the same name and input that had no
//     result when the dialog opened must be the only matching call in its
//     assistant message, so one result cannot resolve an identical sibling;
//     only the proofs below close it. No later batch can hold an identical
//     call while this dialog blocks the current one;
//   - the chain moved on: an assistant message the chain had not written
//     when the dialog opened. While a dialog blocks a call the chain writes
//     none, because the model waits for the whole tool batch; a line Claude
//     Code writes itself (syntheticModel, an API error) proves nothing;
//   - an interrupt of the chain, which Esc and a reject write.
//
// The proofs hold only for lines that follow the asking call in the
// transcript. Claude Code may write the asking message after it starts the
// hook, so the watch arms when it has read that call: as the dialog opens,
// when the chain's newest assistant message holds a matching call with no
// result, else at the first matching call it reads later. A call whose
// input has no hash cannot be told from another, so its watch arms as the
// dialog opens. A transcript first found later may hold an earlier batch
// with its results; such a watch never answers, and the dialog ends by
// Buzz, a signal, the parent or the timeout.
type toolWatch struct {
	locate           func() (string, error)
	path, name, hash string
	// ownChain: the transcript is the asking subagent's own, so its
	// sidechain lines are the chain; otherwise sidechain lines are other
	// chains'.
	ownChain bool
	// armed: the asking call is read, so the lines read from now on follow
	// it. opened: the read as the dialog opened is done. seen holds the
	// assistant message ids read so far, last the newest of them.
	armed, opened bool
	seen          map[string]bool
	last          string
	callID        string
	completed     bool
	failed        bool
	// off is the next byte to read; skip drops the first line of a tail
	// read, which may start mid-line.
	off  int64
	skip bool
	// pending maps each matching call without a result to its assistant
	// message id; batch counts the matching calls of each message.
	pending map[string]string
	batch   map[string]int
}

// transcriptTail is how far back the first read reaches: the call's
// tool_use is among the newest lines.
const transcriptTail = 4 << 20

func newToolWatch(locate func() (string, error), ownChain bool, name string, input json.RawMessage, toolCallID string) *toolWatch {
	w := &toolWatch{locate: locate, ownChain: ownChain, name: name, callID: toolCallID, pending: map[string]string{}, batch: map[string]int{}, seen: map[string]bool{}}
	if hash, ok := actionHash(name, input); ok {
		w.hash = hash
	}
	if w.found() {
		w.read()
		w.opened = true
		w.armed = w.hash == "" || w.asks(w.last)
	}
	return w
}

// asks reports whether the assistant message msg holds a matching call with
// no result.
func (w *toolWatch) asks(msg string) bool {
	if msg == "" {
		return false
	}
	for _, m := range w.pending {
		if m == msg {
			return true
		}
	}
	return false
}

// found reports whether the transcript is located, locating it once.
func (w *toolWatch) found() bool {
	if w.path != "" {
		return true
	}
	path, err := w.locate()
	if err != nil || !filepath.IsAbs(path) {
		return false
	}
	w.path = path
	if fi, err := os.Stat(path); err == nil && fi.Size() > transcriptTail {
		w.off, w.skip = fi.Size()-transcriptTail, true
	}
	return true
}

// answered reads the lines written since the last read and reports whether
// they prove the dialog gone.
func (w *toolWatch) answered() bool { return w.completed || w.found() && w.read() }

func (w *toolWatch) read() bool {
	f, err := os.Open(w.path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Seek(w.off, io.SeekStart); err != nil {
		return false
	}
	rd := bufio.NewReaderSize(f, 64<<10)
	answered := false
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			return answered // a partial last line is read again next time
		}
		w.off += int64(len(line))
		if w.skip {
			w.skip = false
			continue
		}
		e, ok := parseTranscriptLine(strings.TrimSuffix(line, "\n"))
		if !ok || e.Sidechain && !w.ownChain {
			continue
		}
		if e.Type == "assistant" && e.MessageID != "" && !e.APIError && e.Model != syntheticModel {
			answered = answered || w.armed && !w.seen[e.MessageID]
			w.seen[e.MessageID] = true
			w.last = e.MessageID
		}
		answered = answered || w.armed && e.Type == "user" && interrupted(e)
		for _, u := range e.ToolUses {
			if w.callID != "" && u.ID != w.callID {
				continue
			}
			if w.hash != "" && u.Name == w.name && u.Hash == w.hash {
				w.pending[u.ID] = e.MessageID
				w.batch[e.MessageID]++
				// A matching call written after the dialog opened is the
				// asking call.
				w.armed = w.armed || w.opened
			}
		}
		for _, id := range e.ToolResults {
			if msg, ok := w.pending[id]; ok {
				delete(w.pending, id)
				if w.callID == id {
					w.completed = true
					for _, block := range e.Blocks {
						if block.Type == "tool_result" && block.ID == id {
							w.failed = block.Failed
						}
					}
				}
				answered = answered || w.completed || w.armed && msg != "" && w.batch[msg] == 1
			}
		}
	}
}

// interrupted reports a user line that interrupts its chain.
func interrupted(e transcriptEntry) bool {
	for _, b := range e.Blocks {
		if b.Type == "text" && strings.HasPrefix(b.Text, interruptPrefix) {
			return true
		}
	}
	return false
}

// actionHash identifies one exact tool call: SHA-256 over the tool name and
// the canonical tool input. The hook hashes its stdin tool_input and the
// transcript's tool_use input with this same function, so both agree byte
// for byte.
func actionHash(toolName string, input json.RawMessage) (string, bool) {
	canon, ok := canonicalJSON(input)
	if !ok {
		return "", false
	}
	sum := sha256.Sum256([]byte("amq-remote/claude/action\x00" + toolName + "\x00" + string(canon)))
	return "sha256:" + hex.EncodeToString(sum[:]), true
}

// canonicalJSON re-encodes a JSON value with sorted object keys and number
// literals kept as written.
func canonicalJSON(raw json.RawMessage) ([]byte, bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage("null")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	out, err := json.Marshal(v)
	return out, err == nil
}
