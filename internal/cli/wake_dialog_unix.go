//go:build darwin || linux

package cli

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/wakelock"
	"golang.org/x/sys/unix"
)

// wakeDialogHookInput is the part of Claude Code's hook input the receiver
// reads.
type wakeDialogHookInput struct {
	Event          string `json:"hook_event_name"`
	SessionID      string `json:"session_id"`
	ConversationID string `json:"conversation_id"`
	cursorReceiver bool
	codexReceiver  bool
	Tool           string `json:"tool_name"`
	ToolUseID      string `json:"tool_use_id"`
	TranscriptPath string `json:"transcript_path"`
	Cwd            string `json:"cwd"`
	// ToolInput is read only for the kind of a Codex request; no marker
	// carries its text.
	ToolInput json.RawMessage `json:"tool_input"`
	// AgentID and AgentType name the subagent a Claude Code or Codex hook
	// fires in; both are absent on the main thread.
	AgentID             string `json:"agent_id"`
	AgentType           string `json:"agent_type"`
	AgentTranscriptPath string `json:"agent_transcript_path"`
	// Source is why a SessionStart fired: startup, resume, clear, compact
	// or fork.
	Source string `json:"source"`
	// TurnID is the Codex turn (wake_dialog_codex_unix.go).
	TurnID string `json:"turn_id"`
	// ownIdentity reports a hook whose AM_ROOT and AM_ME came from its own
	// environment, not from a thread identity record.
	ownIdentity  bool
	GenerationID string `json:"generation_id"`
	Status       string `json:"status"`
	emptyInput   bool
	// hostPID is the process that ran a Claude Code hook (--host-pid); an
	// open records it as the dialog's host (wakeDialogHookHost).
	hostPID int
}

// wakeDialogMarker is the .wake.dialog content. The wake uses the file's
// presence and, for non-Startup markers, its mtime; tool_use_id scopes a
// PostToolUse close and the transcript proof, and the rest is for diagnosis.
type wakeDialogMarker struct {
	Schema    int    `json:"schema"`
	Event     string `json:"event,omitempty"`
	Harness   string `json:"harness,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Cwd       string `json:"cwd,omitempty"`
	Tool      string `json:"tool,omitempty"`
	ToolUseID string `json:"tool_use_id,omitempty"`
	// TranscriptPath is the Claude Code session transcript the wake reads
	// for proof that Esc or a deny closed the tool call's dialog.
	TranscriptPath string `json:"transcript_path,omitempty"`
	// AgentID names the Claude Code subagent whose dialog this is; only
	// its own transcript (AgentTranscriptPath) can prove the dialog closed.
	AgentID             string `json:"agent_id,omitempty"`
	AgentTranscriptPath string `json:"agent_transcript_path,omitempty"`
	// Host is the process whose dialog this is: the Claude Code process the
	// opening hook ran under, the Codex process that ran the Codex hook, or
	// the agy or Grok relay. Its dialog cannot outlive it, so a host proven gone
	// closes the marker.
	Host *launch.HolderIdentity `json:"host,omitempty"`
	// TurnID is the Codex turn that asked, for diagnosis.
	TurnID            string `json:"turn_id,omitempty"`
	SessionID         string `json:"session_id,omitempty"`
	OpenedAt          string `json:"opened_at"`
	PID               int    `json:"pid,omitempty"`
	SessionGeneration string `json:"session_generation,omitempty"`
	PromptID          string `json:"prompt_id,omitempty"`
	// SignalNonce names only this launch's private signal files.
	SignalNonce string `json:"signal_nonce,omitempty"`
	// RolloutEvidence permits Codex session_meta release on proven versions.
	RolloutEvidence bool `json:"rollout_evidence,omitempty"`
	// Launch is the provider process after coop exec or the managed wrapper
	// execs it. Its exact start identity prevents PID-reuse cleanup.
	Launch *launch.HolderIdentity `json:"launch,omitempty"`
	// Approvals are the Codex permission requests this marker stands for
	// (codexSelfReview); the hold does not read them.
	Approvals []codexApproval `json:"approvals,omitempty"`
}

// wakeDialogSourceInDir is the running wake of harnessName's dialog source.
// It reads only through the canonical agent directory. A Startup marker
// holds until launch-specific provider evidence, exact provider exit, or a
// later clear launch closes it. Unguarded managed Codex and Pi markers also
// have a bounded evidence fallback; guarded markers never release by age.
// For other Claude Code markers, a result for
// the tool call or a new assistant message of its own chain can prove the
// dialog gone; a missing or unreadable transcript, busy lock, or changed
// marker keeps the hold until the next recheck.
//
// A non-Startup marker that proves no open dialog (older than
// wakeDialogQuietHold, dated in the future, unreadable, or behind a detached
// directory) reads as unknown, and so holds input, only while the dialog
// guard of the harness that wrote it (else harnessName) is on. Without the
// guard it reads as closed.
func wakeDialogSourceInDir(agentDir *wakeAgentDir, harnessName string) func(time.Time) (wakeDialogState, error) {
	return wakeDialogSourceLoggingInDir(agentDir, harnessName, func(format string, args ...any) {
		_ = writeWakeLogLine(format, args...)
	})
}

// wakeDialogEvidence applies the same close and age proofs to an entry for
// a running wake and a read-only observer. Only the running wake retires
// a proven entry and revalidates its version under the marker lock.
const startupEvidenceFallback = 120 * time.Second

type wakeDialogEvidence struct {
	view    wakeHoldView
	harness string
	startup startupDialogCache
	handle  string
	logf    func(string, ...any)
	proofs  map[string]*claudeDialogProof
	guard   dialogGuardCache
}

func newWakeDialogEvidence(harness string) wakeDialogEvidence {
	return wakeDialogEvidence{view: wakeOwnerHoldView, harness: harness, proofs: make(map[string]*claudeDialogProof), guard: dialogGuardCache{}}
}

func (e *wakeDialogEvidence) unknown(raw []byte, err error) (wakeDialogState, error) {
	name := wakeDialogMarkerHarness(raw)
	if name == "" {
		name = e.harness
	}
	// The recipient's hook installation is not published by its wake.
	if e.view == recipientHoldView && name == "" {
		return wakeDialogUnknown, err
	}
	if e.view == senderHoldView {
		switch name {
		case harness.Claude, harness.Cursor, harness.Codex, "":
			return wakeDialogUnknown, err
		default:
			return wakeDialogClosed, nil
		}
	}
	if !e.guard.enabled(name) {
		return wakeDialogClosed, nil
	}
	return wakeDialogUnknown, err
}

func (e *wakeDialogEvidence) entryState(entry wakeDialogEntry, now time.Time, read claudeTranscriptReader, retire func(host int) bool) (wakeDialogState, error) {
	raw, info, readErr := entry.raw, entry.info, entry.readErr
	if e.view != senderHoldView && readErr == nil && startupDialogClosed(raw, &e.startup) {
		return wakeDialogClosed, nil
	}
	if host, gone := wakeDialogHostGone(raw); gone && retire(host) {
		return wakeDialogClosed, nil
	}
	if readErr == nil {
		var marker wakeDialogMarker
		if json.Unmarshal(raw, &marker) == nil && marker.Event == wakeDialogStartupEvent && marker.RolloutEvidence && marker.Launch != nil && e.view != wakeOwnerHoldView {
			return wakeDialogOpen, nil
		}
		if json.Unmarshal(raw, &marker) == nil && marker.Event == wakeDialogStartupEvent && e.view == wakeOwnerHoldView {
			if marker.Launch != nil {
				providerState, _ := launch.InspectHolder(*marker.Launch)
				if providerState == launch.LeaseStale && e.retireStartup(marker, retire, "provider exited; Startup closed") {
					return wakeDialogClosed, nil
				}
			}
			if codexEmbeddedStartupReady(marker) && e.retireStartup(marker, retire, "") {
				return wakeDialogClosed, nil
			}
			// Without Claude's dialog hook, folder trust and exact provider
			// exit are the only automatic release evidence. Marker age is not.
			if marker.Harness == launch.ClaudeProvider && marker.Kind == "" && marker.Launch != nil && !e.guard.enabled(marker.Harness) {
				return wakeDialogOpen, nil
			}
			if startupEvidenceFallbackEligible(marker) {
				if startupFallbackDue(marker, info, now) &&
					e.retireStartup(marker, retire, "Startup provider evidence missing for 120s; releasing the hold and removing its signal files") {
					return wakeDialogClosed, nil
				}
				return wakeDialogOpen, nil
			}
			// Guarded Startup markers keep their existing age classification.
			if info != nil {
				if state, _ := classifyWakeDialogMarker(info.ModTime(), true, nil, now); state == wakeDialogOpen {
					return wakeDialogOpen, nil
				}
			}
		}
	}
	proof := e.proofs[entry.name]
	if proof == nil {
		proof = &claudeDialogProof{}
		e.proofs[entry.name] = proof
	}
	if readErr == nil && info != nil && proof.answered(raw, info.ModTime(), read) &&
		retire(0) {
		return wakeDialogClosed, nil
	}
	var modTime time.Time
	if info != nil {
		modTime = info.ModTime()
	}
	state, stateErr := classifyWakeDialogMarker(modTime, true, readErr, now)
	if state == wakeDialogUnknown {
		return e.unknown(raw, stateErr)
	}
	return state, stateErr
}

func startupEvidenceFallbackEligible(marker wakeDialogMarker) bool {
	switch marker.Harness {
	case launch.CodexProvider:
		return marker.RolloutEvidence
	case launch.PiProvider:
		return startupSignalNonce(marker) != ""
	default:
		return false
	}
}

func startupFallbackDue(marker wakeDialogMarker, info os.FileInfo, now time.Time) bool {
	if !startupEvidenceFallbackEligible(marker) {
		return false
	}
	since := time.Time{}
	if info != nil {
		since = info.ModTime()
	} else if openedAt, err := time.Parse(time.RFC3339Nano, marker.OpenedAt); err == nil {
		since = openedAt
	}
	return !since.IsZero() && !since.After(now) && now.Sub(since) >= startupEvidenceFallback
}

func (e *wakeDialogEvidence) retireStartup(marker wakeDialogMarker, retire func(int) bool, reason string) bool {
	if !retire(0) {
		return false
	}
	if err := removeStartupSignalFilesForMarker(e.handle, marker); err != nil && e.logf != nil {
		e.logf("amq wake: Startup signal cleanup failed: %v\n", err)
	}
	if reason != "" && e.logf != nil {
		e.logf("amq wake: %s\n", reason)
	}
	return true
}

// wakeDialogSourceLoggingInDir is wakeDialogSourceInDir writing its wake log
// lines through logf.
func wakeDialogSourceLoggingInDir(agentDir *wakeAgentDir, harnessName string, logf func(format string, args ...any)) func(time.Time) (wakeDialogState, error) {
	evidence := newWakeDialogEvidence(harnessName)
	evidence.handle = filepath.Base(agentDir.path)
	evidence.logf = logf
	return func(now time.Time) (wakeDialogState, error) {
		entries, err := readWakeDialogEntriesInDir(agentDir)
		if err != nil {
			return evidence.unknown(nil, err)
		}
		// Each transcript tail is read at most once per check.
		read := newClaudeTranscriptReader()
		state, stateErr := wakeDialogClosed, error(nil)
		listed := make(map[string]bool, len(entries))
		for _, entry := range entries {
			listed[entry.name] = true
		}
		for name := range evidence.proofs {
			if !listed[name] {
				delete(evidence.proofs, name)
			}
		}
		for _, entry := range entries {
			entryState, entryErr := evidence.entryState(entry, now, read, func(host int) bool {
				if !removeWakeDialogEntryVersion(agentDir, entry) {
					return false
				}
				if host != 0 {
					logf("amq wake: dialog host %d exited; entry closed\n", host)
				}
				return true
			})
			if entryState == wakeDialogOpen || (entryState == wakeDialogUnknown && state == wakeDialogClosed) {
				state, stateErr = entryState, entryErr
			}
		}
		return state, stateErr
	}
}

// wakeStartupTrustReleaseInDir reports whether the agent's Startup marker
// is still present and reads closed only because the harness recorded its
// trust decision. That record proves the trust dialog is gone, not that
// the harness accepts input yet: the harness's SessionStart hook removes
// the marker once the session is ready. Any doubt reads as a trust
// release.
func wakeStartupTrustReleaseInDir(agentDir *wakeAgentDir) func() bool {
	var startup startupDialogCache
	return func() bool {
		entries, err := readWakeDialogEntriesInDir(agentDir)
		if err != nil {
			return true
		}
		for _, entry := range entries {
			if entry.readErr != nil || startupDialogClosed(entry.raw, &startup) {
				return true
			}
		}
		return false
	}
}

// wakeDialogHoldReasonInDir says why the agent's markers hold input, for the
// held-doorbell notice. A marker that cannot be
// read or parsed gives the generic reason. The generation names the set of
// markers, so a new or changed marker starts a new hold.
func wakeDialogHoldReasonInDir(agentDir *wakeAgentDir) func(time.Time) wakeDialogHoldCause {
	return func(now time.Time) wakeDialogHoldCause {
		entries, err := readWakeDialogEntriesInDir(agentDir)
		if err != nil {
			return wakeDialogHoldCause{marker: true}
		}
		if len(entries) == 0 {
			return wakeDialogHoldCause{}
		}
		hash := sha256.New()
		cause := wakeDialogHoldCause{marker: true, busy: true}
		for i, entry := range entries {
			var marker wakeDialogMarker
			if entry.readErr != nil || json.Unmarshal(entry.raw, &marker) != nil {
				return wakeDialogHoldCause{marker: true}
			}
			if i == 0 && marker.Schema == 1 && wakeDialogMarkerHarness(entry.raw) == harness.Claude && marker.Event == "PermissionRequest" && marker.Host != nil {
				cause.session, cause.host = marker.SessionID, marker.Host
			} else if marker.Schema != 1 || marker.SessionID != cause.session || marker.Host == nil || cause.host == nil || *marker.Host != *cause.host || marker.Event != "PermissionRequest" || wakeDialogMarkerHarness(entry.raw) != harness.Claude {
				cause.session, cause.host = "", nil
			}
			cause.busy = cause.busy && agyTurnMarker(marker)
			_, _ = fmt.Fprintf(hash, "%s\x00%d\x00", entry.name, len(entry.raw))
			_, _ = hash.Write(entry.raw)
		}
		if len(entries) == 1 && entries[0].name == "" {
			hash = sha256.New()
			_, _ = hash.Write(entries[0].raw)
		}
		cause.generation = hex.EncodeToString(hash.Sum(nil))
		// Transcript inspection is needed only when the notice is actually due.
		cause.noticeReason = func() string {
			handle := filepath.Base(agentDir.path)
			root := filepath.Dir(filepath.Dir(agentDir.path))
			if hold := inspectWakeDialogEntries(entries, "", root, handle, now, recipientHoldView).delivery; hold != nil {
				if hold.Kind == "startup" {
					return "Mail waits behind " + hold.description() + ". " + wakeStartupHeldStep
				}
				return "Mail waits behind " + hold.description()
			}
			return wakeDialogGenericHoldReason
		}
		return cause
	}
}

// wakeStartupHeldStep ends the held notice of a Startup marker. The marker
// shows only that a startup screen may be open, so the step also holds when
// none is. The request is the command the doorbell types, and amq coop exec
// sets the seat's root and handle, so the notice names no path.
const wakeStartupHeldStep = "Open the seat's terminal and answer the prompt. If none shows, tell the agent to run amq drain --include-body"

// wakeDialogHoldDetailInDir names the markers that hold input for the wake
// log: each one's event, kind, harness, tool and age by mtime. Marker fields
// are quoted, so no hook input reaches the log raw.
func wakeDialogHoldDetailInDir(agentDir *wakeAgentDir) func(time.Time) string {
	return func(now time.Time) string {
		entries, err := readWakeDialogEntriesInDir(agentDir)
		switch {
		case err != nil:
			return "marker unreadable"
		case len(entries) == 0:
			return "no marker"
		}
		details := make([]string, 0, len(entries))
		for _, entry := range entries {
			details = append(details, wakeDialogEntryDetail(entry, now))
		}
		return strings.Join(details, "; ")
	}
}

func wakeDialogEntryDetail(entry wakeDialogEntry, now time.Time) string {
	if entry.readErr != nil {
		return "marker unreadable"
	}
	var marker wakeDialogMarker
	if json.Unmarshal(entry.raw, &marker) != nil {
		return "marker unparsable"
	}
	harness := marker.Harness
	if harness == "" && marker.Event != wakeDialogStartupEvent {
		harness = "claude" // Claude Code dialog hooks write no harness
	}
	transcript := "none"
	if marker.TranscriptPath != "" && harness == "claude" && (marker.ToolUseID != "" || claudePermissionMarker(marker)) {
		transcript = "no proof yet"
		if _, err := claudeDialogAnswered(marker, entry.info.ModTime()); err != nil {
			transcript = fmt.Sprintf("unreadable, holding: %q", err.Error())
		}
	}
	return fmt.Sprintf("marker event=%q kind=%q harness=%q tool=%q age=%s transcript=%s",
		marker.Event, marker.Kind, harness, marker.Tool, now.Sub(entry.info.ModTime()).Round(time.Second), transcript)
}

// runWakeDialog is the hook receiver. Errors after the arguments parse
// return nil: a hook must never block Claude Code, and a missing identity or
// mailbox only leaves today's behavior. It prints nothing on stdout, so it
// never decides a PreToolUse or PermissionRequest.
func runWakeDialog(args []string, stdin io.Reader) error {
	fs := flag.NewFlagSet("wake dialog", flag.ContinueOnError)
	meFlag := fs.String("me", defaultMe(), "Agent handle (or AM_ME)")
	rootFlag := fs.String("root", "", "Root directory for the queue (default: AM_ROOT, else .amqrc discovery from the hook's cwd)")
	harness := fs.String("harness", "claude", "Hook input of claude, codex or cursor")
	hostPID := fs.Int("host-pid", 0, "Pid of the process that ran the hook ($PPID); a Claude Code open records it as the dialog's host")
	openedAt := fs.String("opened-at", "", "Exact Startup marker opening timestamp for operator close")
	kind := fs.String("kind", "", "Exact Startup marker kind for operator close")
	startupToken := fs.String("startup-token", "", "Launch-local Startup signal token")
	sessionID := fs.String("session-id", "", "Provider session for a launch-local Startup signal")
	usage := usageWithFlags(fs, "amq wake dialog [--me <agent>] [--root <path>] [--harness claude|codex|cursor] [--host-pid <pid>] open|close|submit|close-startup",
		"Claude Code hook receiver for the wake dialog guard; amq wake install-dialog-hook",
		"installs it. Reads the hook input JSON on stdin.",
		"",
		"open writes <root>/agents/<me>/.wake.dialog; the wake writes no terminal input while",
		"it is present. close removes it; a close with a tool_use_id removes only the marker",
		"of that tool call, and a close with unreadable input keeps it. A close with empty",
		"stdin removes it. With --harness codex or cursor only a turn or session event",
		"removes it; for codex without AM_* the seat is the one amq coop exec recorded for",
		"the hook's session_id.",
		"On macOS a Claude, Codex or Cursor submit hook records the submitting host and closes the dialog.",
		"close-startup takes --opened-at and --kind, reads no stdin, and removes only that exact Startup marker.",
		"A late provider-token close exits 0 quietly; an unmatched operator close returns not found.")
	if handled, err := parseFlagsAllowPositionals(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if fs.NArg() != 1 || (fs.Arg(0) != "open" && fs.Arg(0) != "close" && fs.Arg(0) != "submit" && fs.Arg(0) != "close-startup") {
		return UsageError("wake dialog needs exactly one of open, close, submit or close-startup")
	}
	closeStartup := fs.Arg(0) == "close-startup"
	if closeStartup && (!flagWasVisited(fs, "opened-at") || !flagWasVisited(fs, "kind")) {
		return UsageError("wake dialog close-startup requires --opened-at and --kind")
	}
	open := fs.Arg(0) == "open"
	codex := !closeStartup && *harness == "codex"
	turn := !closeStartup && (codex || *harness == "cursor")
	if !closeStartup && !turn && *harness != "claude" {
		return UsageError("wake dialog --harness must be claude, codex or cursor")
	}

	var in wakeDialogHookInput
	if closeStartup {
		in.emptyInput = true
	} else {
		inputErr := json.NewDecoder(io.LimitReader(stdin, maxWakeDialogHookInputBytes)).Decode(&in)
		if errors.Is(inputErr, io.EOF) {
			inputErr = nil
			in.emptyInput = true
		}
		if !open && inputErr != nil {
			return nil
		}
		in.ownIdentity = hasOwnHookIdentity()
		if codex && adoptCodexHookIdentity(in.SessionID) != nil {
			return nil
		}
	}
	in.hostPID = *hostPID
	in.cursorReceiver = !closeStartup && *harness == "cursor"
	in.codexReceiver = codex

	root := *rootFlag
	if root == "" {
		// Discovery reads cwd; the hook's cwd field is the session's.
		if strings.TrimSpace(os.Getenv(envRoot)) == "" && filepath.IsAbs(in.Cwd) {
			_ = os.Chdir(in.Cwd)
		}
		var err error
		if root, err = resolveDefaultRoot(); err != nil {
			return nil
		}
	}
	root = resolveRoot(root)
	if *meFlag == "" {
		*meFlag = defaultMe() // an adopted Codex identity
	}
	me, err := normalizeHandle(*meFlag)
	if err != nil {
		return nil
	}
	// The hook changes only a hold marker in the seat's own mailbox, so an
	// identity pin that names this exact root outranks the folder check.
	if err := guardMailboxContextFor(fs, "wake dialog", root, false, false, *rootFlag != "", true); err != nil {
		_ = writeStderr("%v\n", err)
		return nil
	}
	agentDir, err := openExistingWakeAgentDir(root, me)
	if err != nil {
		if closeStartup && *startupToken == "" {
			return NotFoundError("exact Startup marker: %v", err)
		}
		return nil
	}
	defer func() { _ = agentDir.Close() }()
	closeErr := agentDir.withFD(func(dirfd int) error {
		if closeStartup {
			return closeStartupMarkerAt(dirfd, agentDir, *openedAt, *kind, *startupToken, *sessionID)
		}
		if codex && in.Event == "UserPromptSubmit" {
			recordWakeSubmit(dirfd, agentDir, in)
		}
		if in.cursorReceiver && fs.Arg(0) == "submit" {
			recordWakeSubmit(dirfd, agentDir, in)
		}
		if !open && !turn {
			if fs.Arg(0) == "submit" {
				recordWakeSubmit(dirfd, agentDir, in)
			}
			acknowledgeClaudeNativeHook(dirfd, agentDir, in)
		}
		switch {
		case turn && open:
			return writeTurnDialogMarker(dirfd, agentDir, in, *harness)
		case turn:
			return clearTurnDialogMarker(dirfd, agentDir, in)
		case open:
			return writeWakeDialogMarker(dirfd, agentDir, in)
		}
		return clearWakeDialogMarker(dirfd, agentDir, in)
	})
	if closeStartup && *startupToken == "" && closeErr != nil {
		if errors.Is(closeErr, errStartupMarkerNotFound) {
			return NotFoundError("exact Startup marker not found")
		}
		return ActionRequiredError("Startup close evidence refused: %v", closeErr)
	}
	return nil
}

// writeWakeDialogMarker writes the entry of the dialog in opens, keyed by
// its session, subagent (or main thread) and tool call
// (wakeDialogEntryName); the same key replaces its own entry, and no open
// replaces another dialog's entry. A PermissionRequest names no tool call,
// so its entry closes only by its session's events or its transcript proof:
// a PostToolUse of a call Claude Code allowed without asking, with the same
// tool and input, would close a dialog that still shows.
func writeWakeDialogMarker(dirfd int, agentDir *wakeAgentDir, in wakeDialogHookInput) error {
	var promptID string
	if in.Event == "PermissionRequest" {
		promptID = dialog.ClaudePromptID(in.SessionID, in.AgentID, in.Tool, in.ToolUseID)
	}
	raw, err := json.Marshal(wakeDialogMarker{
		Schema:              1,
		Event:               in.Event,
		Tool:                in.Tool,
		ToolUseID:           in.ToolUseID,
		PromptID:            promptID,
		TranscriptPath:      in.TranscriptPath,
		AgentID:             in.AgentID,
		AgentTranscriptPath: in.AgentTranscriptPath,
		Host:                wakeDialogHookHost(in.hostPID),
		SessionID:           in.SessionID,
		OpenedAt:            time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return err
	}
	return writeWakeDialogEntryAt(dirfd, agentDir, wakeDialogEntryName(in.SessionID, in.AgentID, in.ToolUseID), append(raw, '\n'))
}

// replaceWakeDialogMarkerAt installs data as the marker by an exclusive
// temp file and a rename, without fsync or read-back: the marker is
// advisory, and a marker lost in a crash leaves the wake as it is without the
// hook. The open runs as the dialog renders, so it must not wait on the disk.
func replaceWakeDialogMarkerAt(dirfd int, agentDir *wakeAgentDir, data []byte) error {
	return replaceWakeDialogMarkerUnlessAt(dirfd, agentDir, data, nil)
}

func replaceStartupDialogMarkerAt(dirfd int, agentDir *wakeAgentDir, data []byte) error {
	return replaceWakeDialogMarkerUnlessDurableAt(dirfd, agentDir, data, nil, true)
}

// replaceWakeDialogMarkerUnlessAt is replaceWakeDialogMarkerAt that keeps
// the present marker when keep accepts its bytes; the read and the
// replacement share the marker lock. Inside a directory of entries the
// single-file marker is its legacy entry.
func replaceWakeDialogMarkerUnlessAt(dirfd int, agentDir *wakeAgentDir, data []byte, keep func(current []byte) bool) error {
	return replaceWakeDialogMarkerUnlessDurableAt(dirfd, agentDir, data, keep, false)
}

func replaceStartupDialogMarkerUnlessAt(dirfd int, agentDir *wakeAgentDir, data []byte, keep func(current []byte) bool) error {
	return replaceWakeDialogMarkerUnlessDurableAt(dirfd, agentDir, data, keep, true)
}

func replaceWakeDialogMarkerUnlessDurableAt(dirfd int, agentDir *wakeAgentDir, data []byte, keep func(current []byte) bool, durable bool) error {
	temp, err := createWakeDialogTemp(dirfd)
	if err != nil {
		return err
	}
	defer temp.discard()
	if err := temp.write(data, durable); err != nil {
		return err
	}
	return withWakeDialogMarkerLock(dirfd, func() error {
		return temp.install(agentDir, keep, durable)
	})
}

// updateWakeDialogMarkerUnlessAt is replaceWakeDialogMarkerUnlessAt for a
// marker that carries facts of the present ones: build makes the new bytes
// from the present entries under the marker lock, so no marker that another
// hook installs in between is lost.
func updateWakeDialogMarkerUnlessAt(dirfd int, agentDir *wakeAgentDir, build func(present []wakeDialogEntry) ([]byte, error), keep func(current []byte) bool) error {
	temp, err := createWakeDialogTemp(dirfd)
	if err != nil {
		return err
	}
	defer temp.discard()
	return withWakeDialogMarkerLock(dirfd, func() error {
		data, err := build(readWakeDialogEntriesAt(dirfd, agentDir.path))
		if err != nil {
			return err
		}
		if err := temp.write(data, false); err != nil {
			return err
		}
		return temp.install(agentDir, keep, false)
	})
}

const wakeDialogMarkerLabel = "wake dialog marker"

// wakeDialogTemp is the exclusive temp file of one marker replacement.
type wakeDialogTemp struct {
	dirfd     int
	name      string
	file      *os.File
	installed bool
}

func createWakeDialogTemp(dirfd int) (*wakeDialogTemp, error) {
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, fmt.Errorf("generate %s temp name: %w", wakeDialogMarkerLabel, err)
	}
	name := fmt.Sprintf(".%s.tmp.%d.%s", strings.TrimLeft(wakeDialogFileName, "."), os.Getpid(), hex.EncodeToString(nonce[:]))
	fd, err := unix.Openat(dirfd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create %s temp: %w", wakeDialogMarkerLabel, err)
	}
	return &wakeDialogTemp{dirfd: dirfd, name: name, file: os.NewFile(uintptr(fd), name)}, nil
}

// discard closes the temp file and removes it unless it was installed.
func (t *wakeDialogTemp) discard() {
	_ = t.file.Close()
	if !t.installed {
		_ = wakeUnlinkAt(t.dirfd, t.name, 0)
	}
}

func (t *wakeDialogTemp) write(data []byte, durable bool) error {
	if n, err := t.file.Write(data); err != nil {
		return fmt.Errorf("write %s temp: %w", wakeDialogMarkerLabel, err)
	} else if n != len(data) {
		return fmt.Errorf("write %s temp: %w", wakeDialogMarkerLabel, io.ErrShortWrite)
	}
	if durable {
		if err := t.file.Sync(); err != nil {
			return fmt.Errorf("sync %s temp: %w", wakeDialogMarkerLabel, err)
		}
	}
	if err := t.file.Close(); err != nil {
		return fmt.Errorf("close %s temp: %w", wakeDialogMarkerLabel, err)
	}
	return nil
}

// install renames the written temp file to the marker under the caller's
// marker lock, unless keep accepts the present marker's bytes.
func (t *wakeDialogTemp) install(agentDir *wakeAgentDir, keep func(current []byte) bool, durable bool) error {
	slotFD, slot := t.dirfd, wakeDialogFileName
	dir, entries, err := openWakeDialogEntriesAt(t.dirfd, agentDir.path)
	if err != nil {
		return err
	}
	if entries {
		defer func() { _ = dir.Close() }()
		slotFD, slot = int(dir.Fd()), wakeDialogLegacyEntry
	}
	if err := validateWakeRepairMetadataDestinationAt(slotFD, agentDir, slot, wakeDialogMarkerLabel); err != nil {
		return err
	}
	if keep != nil {
		current, _, exists, err := readWakeRepairMetadataAt(slotFD, slot, wakeDialogMarkerLabel,
			filepath.Join(agentDir.path, slot), maxWakeMetadataFileBytes)
		if err != nil {
			return err
		}
		if exists && keep(current) {
			return nil
		}
	}
	if err := wakeRenameAt(t.dirfd, t.name, slotFD, slot); err != nil {
		return fmt.Errorf("install %s: %w", wakeDialogMarkerLabel, err)
	}
	t.installed = true
	if durable {
		if err := unix.Fsync(slotFD); err != nil {
			return fmt.Errorf("sync %s directory: %w", wakeDialogMarkerLabel, err)
		}
	}
	return nil
}

// touchWakeDialogMarkerIf sets the marker's modification time to now, and
// changes nothing else, when its bytes equal want; the read and the change
// share the marker lock. It reports whether it did.
func touchWakeDialogMarkerIf(dirfd int, agentDir *wakeAgentDir, want []byte) (bool, error) {
	const label = "wake dialog marker"
	touched := false
	err := withWakeDialogMarkerLock(dirfd, func() error {
		slotFD, slot := dirfd, wakeDialogFileName
		dir, entries, err := openWakeDialogEntriesAt(dirfd, agentDir.path)
		if err != nil {
			return err
		}
		if entries {
			defer func() { _ = dir.Close() }()
			slotFD, slot = int(dir.Fd()), wakeDialogLegacyEntry
		}
		current, _, exists, err := readWakeRepairMetadataAt(slotFD, slot, label,
			filepath.Join(agentDir.path, slot), maxWakeMetadataFileBytes)
		if err != nil || !exists || !bytes.Equal(current, want) {
			return err
		}
		now := unix.NsecToTimespec(time.Now().UnixNano())
		if err := unix.UtimesNanoAt(slotFD, slot, []unix.Timespec{now, now}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return fmt.Errorf("touch %s: %w", label, err)
		}
		touched = true
		return nil
	})
	return touched, err
}

// wakeDialogLockFileName serializes every change of the dialog marker.
const wakeDialogLockFileName = ".wake.dialog.lock"

// withWakeDialogMarkerLock runs fn holding the marker lock, so a
// replacement and a conditional removal never interleave: a writer cannot
// replace the marker between a remover's read and its unlink, and a guarded
// writer reads and replaces under it. The wake takes it only to remove a
// marker whose recorded host process (Claude Code, Codex or the agy relay)
// is proven gone, or a Claude Code marker whose transcript proves its
// dialog gone, and never waits for it.
func withWakeDialogMarkerLock(dirfd int, fn func() error) error {
	return lockWakeDialogMarker(dirfd, unix.LOCK_EX, fn)
}

// errWakeDialogLockBusy is a non-blocking marker lock held by a hook.
var errWakeDialogLockBusy = errors.New("wake dialog marker lock busy")

func lockWakeDialogMarker(dirfd, how int, fn func() error) error {
	fd, err := unix.Openat(dirfd, wakeDialogLockFileName, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return fmt.Errorf("open wake dialog marker lock: %w", err)
	}
	defer func() { _ = unix.Close(fd) }()
	for {
		err = unix.Flock(fd, how)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if errors.Is(err, unix.EWOULDBLOCK) {
		return errWakeDialogLockBusy
	}
	if err != nil {
		return fmt.Errorf("lock wake dialog marker: %w", err)
	}
	return fn()
}

// removeWakeDialogMarkerIf removes the single-file marker, or inside a
// directory of entries its legacy entry, when remove accepts its current
// bytes, under the marker lock.
func removeWakeDialogMarkerIf(dirfd int, agentDir *wakeAgentDir, remove func(current []byte) bool) error {
	return withWakeDialogMarkerLock(dirfd, func() error {
		return removeWakeDialogEntriesAt(dirfd, agentDir, func(name string, raw []byte, _ os.FileInfo) bool {
			return (name == "" || name == wakeDialogLegacyEntry) && remove(raw)
		})
	})
}

var (
	errStartupMarkerNotFound = errors.New("exact Startup marker not found")
	errStartupCloseEvidence  = errors.New("startup close evidence does not match")
)

// closeStartupMarkerAt removes only the operator-named Startup marker. It
// cannot close a permission/turn marker or a newer Startup launch. Provider
// callers ignore these errors so a late hook exits quietly.
func closeStartupMarkerAt(dirfd int, agentDir *wakeAgentDir, openedAt, kind, startupToken, sessionID string) error {
	sawExact, removed := false, false
	err := removeWakeDialogMarkerIf(dirfd, agentDir, func(current []byte) bool {
		var marker wakeDialogMarker
		if json.Unmarshal(current, &marker) != nil || marker.Schema != 1 || marker.Event != wakeDialogStartupEvent ||
			marker.OpenedAt != openedAt || marker.Kind != kind {
			return false
		}
		sawExact = true
		if startupToken != "" && (marker.PromptID != startupToken || marker.Launch == nil || !launch.RunsUnderProcess(*marker.Launch)) {
			return false
		}
		if sessionID != "" && marker.SessionID != sessionID {
			return false
		}
		if marker.Kind == claudeNativeStartupKind {
			removed = acknowledgeClaudeNativeOperatorClose(dirfd, agentDir, marker)
			return removed
		}
		removed = true
		return true
	})
	if err != nil {
		return err
	}
	if removed {
		return nil
	}
	if sawExact {
		return errStartupCloseEvidence
	}
	return errStartupMarkerNotFound
}

// clearWakeDialogMarker checks the current marker under its lock. A marker
// the Claude Code dialog hook opened, keyed entry, legacy entry or single
// file, closes only by a proof that its own dialog closed
// (wakeDialogEntriesClosedBy). Any other single-file marker keeps the rules
// of wakeDialogMarkerClosedBy.
func clearWakeDialogMarker(dirfd int, agentDir *wakeAgentDir, in wakeDialogHookInput) error {
	return withWakeDialogMarkerLock(dirfd, func() error {
		return removeWakeDialogEntriesAt(dirfd, agentDir, func(name string, raw []byte, _ os.FileInfo) bool {
			if wakelock.IsDialogEntryName(name) || claudeDialogHookMarker(raw) {
				return wakeDialogEntriesClosedBy(raw, in)
			}
			return wakeDialogMarkerClosedBy(dirfd, agentDir, raw, in)
		})
	})
}

// wakeDialogMarkerClosedBy reports whether a hook event closes a
// single-file marker no Claude Code dialog hook wrote. Cursor can queue a
// prompt during an approval and sends abort/error stop hooks without
// waiting; neither may release a later turn's hold.
func wakeDialogMarkerClosedBy(dirfd int, agentDir *wakeAgentDir, raw []byte, in wakeDialogHookInput) bool {
	var marker wakeDialogMarker
	decoded := json.Unmarshal(raw, &marker) == nil
	if decoded && marker.Kind == claudeNativeStartupKind {
		return acknowledgeClaudeNativeStartup(dirfd, agentDir, marker, in)
	}
	if decoded && marker.Harness == "cursor" {
		return cursorDialogCloseMatches(marker, in)
	}
	// A marker of another harness, such as a Codex approval or Startup
	// marker, closes only by that harness's own hooks or an operator's
	// close with empty input. A Codex approval marker with no host also
	// closes here (codexMarkerWithoutHost).
	if decoded && !in.emptyInput && marker.Harness != "" && marker.Harness != launch.ClaudeProvider && !codexMarkerWithoutHost(marker) {
		return false
	}
	return in.ToolUseID == "" || marker.ToolUseID == in.ToolUseID
}

func runWakeInstallDialogHook(args []string) error {
	fs := flag.NewFlagSet("wake install-dialog-hook", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "Print the hooks without changing the settings file")
	harness := fs.String("harness", "claude", "claude, codex, cursor, or all (each harness whose home exists)")
	usage := usageWithFlags(fs, "amq wake install-dialog-hook [--dry-run] [--harness claude|codex|cursor|all]",
		"Install the wake dialog guard hooks in $CLAUDE_CONFIG_DIR/settings.json (default",
		"~/.claude/settings.json), with --harness codex in $CODEX_HOME/hooks.json",
		"(in Codex /hooks, review and trust the entries named "+codexDialogHookLabel+"),",
		"or with --harness cursor in ~/.cursor/hooks.json (Cursor reads it when a session",
		"starts; it holds the doorbell from a tool call to the end of that turn).",
		"",
		"While Claude Code shows AskUserQuestion, ExitPlanMode or a permission dialog,",
		"the hooks keep a marker in the agent's mailbox and every wake of that agent",
		"holds its doorbell, so injected input cannot answer the dialog. The hooks find",
		"the agent through AM_ME and AM_ROOT in the Claude Code environment, which",
		"amq coop exec and amq launch set; without them the guard does nothing.",
		"",
		"Running again keeps the same entries and replaces entries of another amq",
		"binary. Other settings and hooks are not changed. Running Claude Code",
		"sessions pick the change up through the settings watcher; if /hooks does not",
		"list the AMQ_DIALOG_HOOK entries, restart the session.")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	claudeOn, codexOn, cursorOn, skipped, err := dialogHookHarnesses(*harness)
	if err != nil {
		return err
	}
	if err := reportSkippedHarnesses(skipped, "install"); err != nil {
		return err
	}
	bin, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve the amq binary for the dialog hook: %w", err)
	}
	var version dialogguard.ClaudeVersion
	known := false
	var probeErr error
	if claudeOn {
		version, known, probeErr = dialogguard.ProbeClaudeVersion()
		if probeErr != nil && !dialogguard.ClaudeProbeMayInstallBase(probeErr) {
			return fmt.Errorf("cannot verify Claude version for dialog hooks: %w; run the command again", probeErr)
		}
		if !known {
			if err := writeStdout("PostToolUseFailure and SubagentStop are not added: %v; existing entries stay\n", probeErr); err != nil {
				return err
			}
		}
	}
	if codexOn {
		if err := installCodexDialogHook(bin, *dryRun); err != nil {
			return err
		}
	}
	if cursorOn {
		if err := installCursorDialogHook(bin, *dryRun); err != nil {
			return err
		}
	}
	if !claudeOn {
		return nil
	}
	hooks := dialogguard.ClaudeHooks(bin, dialogguard.ClaudeEventsFor(version, known))
	if *dryRun {
		return printDialogHooks(hooks)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home for the dialog hook: %w", err)
	}
	if err := claude.InstallCommandHooks(home, hooks); err != nil {
		return err
	}
	return writeStdout(
		"dialog hook installed in %s\n"+
			"The guard needs AM_ME and AM_ROOT in the Claude Code environment (amq coop exec\n"+
			"and amq launch set them). Running sessions pick it up through the settings\n"+
			"watcher; if /hooks does not list it, restart the session.\n",
		claude.SettingsPath(home),
	)
}

// printDialogHooks prints the hooks an install would write, one per line.
func printDialogHooks(hooks []hookfile.CommandHook) error {
	for _, hook := range hooks {
		matcher := hook.Matcher
		if matcher == "" {
			matcher = "(all)"
		}
		if err := writeStdout("%s\t%s\ttimeout=%ds\t%s\n", hook.Event, matcher, hook.Timeout, hook.Command); err != nil {
			return err
		}
	}
	return nil
}

// dialogHookHarnesses reads --harness: claude, codex, cursor, or all. Named
// selectors always select that harness with no skipped Harnesses; the
// underlying installer creates its directory on absence (InstallCommandHooksAt).
// With --harness all each harness under the fixed claude/codex/cursor order
// is selected only when its directory exists; skippedHarnesses names every
// harness under that order that was not selected, paired with the directory
// path and a short Reason classifying why ("absent" / "not a directory" /
// "stat: <err>"). The list is empty when every selected harness directory
// exists.
type skippedHarness struct {
	Name   string
	Dir    string
	Reason string
}

// describeMissingDir returns Reason "" when path is an existing directory,
// or the classification of why the path cannot act as a harness home.
// os.Stat errors that are not IsNotExist are surfaced as the underlying
// errno so a permission error does not read as an absent directory.
func describeMissingDir(path string) string {
	info, err := os.Stat(path)
	switch {
	case err == nil && info.IsDir():
		return ""
	case os.IsNotExist(err):
		return "absent"
	case err != nil:
		return err.Error()
	default:
		return "not a directory"
	}
}

// dialogHarnessHomeDir returns the directory the installer would write for
// the named harness (cwd-relative path resolvers handle the expansion of
// CLAUDE_CONFIG_DIR, CODEX_HOME, and ~/.cursor).
func dialogHarnessHomeDir(harness string) (string, error) {
	switch harness {
	case "claude":
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Dir(claude.SettingsPath(home)), nil
	case "codex":
		path, err := codexHooksPath()
		if err != nil {
			return "", err
		}
		return filepath.Dir(path), nil
	case "cursor":
		path, err := cursorHooksPath()
		if err != nil {
			return "", err
		}
		return filepath.Dir(path), nil
	}
	return "", fmt.Errorf("unknown harness %q", harness)
}

func dialogHookHarnesses(harness string) (claudeOn, codexOn, cursorOn bool, skipped []skippedHarness, err error) {
	switch harness {
	case "claude":
		return true, false, false, nil, nil
	case "codex":
		return false, true, false, nil, nil
	case "cursor":
		return false, false, true, nil, nil
	case "all":
		for _, h := range []string{"claude", "codex", "cursor"} {
			dir, e := dialogHarnessHomeDir(h)
			if e != nil {
				continue
			}
			if reason := describeMissingDir(dir); reason == "" {
				switch h {
				case "claude":
					claudeOn = true
				case "codex":
					codexOn = true
				case "cursor":
					cursorOn = true
				}
			} else {
				skipped = append(skipped, skippedHarness{Name: h, Dir: dir, Reason: reason})
			}
		}
		return claudeOn, codexOn, cursorOn, skipped, nil
	}
	return false, false, false, nil, UsageError("--harness must be claude, codex, cursor or all")
}

// reportSkippedHarnesses prints one stdout line per skipped harness in the
// fixed selector order.
func reportSkippedHarnesses(skipped []skippedHarness, verb string) error {
	for _, s := range skipped {
		if err := writeStdout("%s-dialog-hook: skipped harness %s (directory %s %s)\n", verb, s.Name, s.Dir, s.Reason); err != nil {
			return err
		}
	}
	return nil
}

func runWakeUninstallDialogHook(args []string) error {
	fs := flag.NewFlagSet("wake uninstall-dialog-hook", flag.ContinueOnError)
	harness := fs.String("harness", "claude", "claude, codex, cursor, or all (each harness whose home exists)")
	usage := usageWithFlags(fs, "amq wake uninstall-dialog-hook [--harness claude|codex|cursor|all]",
		"Remove the wake dialog guard hooks (AMQ_DIALOG_HOOK entries) from",
		"$CLAUDE_CONFIG_DIR/settings.json (default ~/.claude/settings.json),",
		"$CODEX_HOME/hooks.json with --harness codex, or",
		"~/.cursor/hooks.json with --harness cursor.",
		"Other settings and hooks are not changed.")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	claudeOn, codexOn, cursorOn, skipped, err := dialogHookHarnesses(*harness)
	if err != nil {
		return err
	}
	if err := reportSkippedHarnesses(skipped, "uninstall"); err != nil {
		return err
	}
	if codexOn {
		if err := uninstallCodexDialogHook(); err != nil {
			return err
		}
	}
	if cursorOn {
		if err := uninstallCursorDialogHook(); err != nil {
			return err
		}
	}
	if !claudeOn {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home for the dialog hook: %w", err)
	}
	if err := claude.UninstallCommandHooks(home, wakeDialogHookMarker, dialogguard.ClaudeEvents); err != nil {
		return err
	}
	return writeStdout("dialog hook removed from %s\n", claude.SettingsPath(home))
}

// checkClaudeDialogHook reports a missing or partly installed dialog hook,
// or one whose amq binary is gone, when ~/.claude exists. It is read-only.
func checkClaudeDialogHook() (doctorCheck, bool) {
	return claudeDialogHookCheck(dialogguard.InstalledClaudeVersion())
}

// claudeDialogHookCheck is checkClaudeDialogHook for a known or unknown
// Claude Code version. An unknown version needs only the ungated events, so
// the check runs without starting claude.
func claudeDialogHookCheck(version dialogguard.ClaudeVersion, known bool) (doctorCheck, bool) {
	home, err := os.UserHomeDir()
	if err != nil {
		return doctorCheck{}, false
	}
	path := claude.SettingsPath(home)
	if info, err := os.Stat(filepath.Dir(path)); err != nil || !info.IsDir() {
		return doctorCheck{}, false
	}
	check := dialogguard.CheckClaudeAt(path, version, known)
	status := "warn"
	if check.State == dialogguard.OK {
		status = "ok"
	}
	needsInstall := check.State == dialogguard.Missing || check.State == dialogguard.Incomplete || check.State == dialogguard.Stale
	result := doctorCheck{Name: "Claude dialog hook", Status: status, Message: check.Message, dialogHookNeedsInstall: needsInstall}
	if check.State == dialogguard.Unreadable {
		result.dialogHookReadErr = errors.New(check.Message)
		if check.ReadError() != nil {
			result.dialogHookReadErr = dialogHookErrorCause(check.ReadError())
		}
	}
	return result, true
}

// dialogGuardEnabled reports whether the AMQ dialog hook of the harness
// name is installed, which is the opt-in that lets a marker that proves no
// open dialog keep holding input: in full with its amq binary present, and
// for Codex trusted and enabled in /hooks. Only Claude Code, Codex and
// Cursor have one. The agy and Grok status relays and the pi extension are
// not visible to the wake, so their markers hold only while they prove an
// open prompt or turn. It starts no process.
func dialogGuardEnabled(name string) bool {
	var check func() (doctorCheck, bool)
	switch name {
	case harness.Claude:
		check = func() (doctorCheck, bool) { return claudeDialogHookCheck(dialogguard.ClaudeVersion{}, false) }
	case harness.Codex:
		check = checkCodexDialogHook
	case harness.Cursor:
		check = checkCursorDialogHook
	default:
		return false
	}
	result, ok := check()
	return ok && result.Status == "ok"
}

// dialogGuardCache keeps the last dialogGuardEnabled answer per harness
// while the files that decide it and the presence of the hooks' amq
// binaries are unchanged, so a wake that rechecks a marker does not reparse
// the hooks files each time, and a removed binary turns the guard off.
type dialogGuardCache map[string]dialogGuardCacheEntry

type dialogGuardCacheEntry struct {
	stamp   string
	bins    []string
	present string
	enabled bool
}

func (c dialogGuardCache) enabled(name string) bool {
	stamp := dialogGuardStamp(name)
	if entry, ok := c[name]; ok && entry.stamp == stamp && entry.present == binariesPresent(entry.bins) {
		return entry.enabled
	}
	bins := dialogHookBinaries(name)
	entry := dialogGuardCacheEntry{stamp: stamp, bins: bins, present: binariesPresent(bins), enabled: dialogGuardEnabled(name)}
	c[name] = entry
	return entry.enabled
}

// binariesPresent records which of bins exist, one byte each.
func binariesPresent(bins []string) string {
	present := make([]byte, len(bins))
	for i, bin := range bins {
		present[i] = '0'
		if _, err := os.Stat(bin); err == nil {
			present[i] = '1'
		}
	}
	return string(present)
}

// dialogHookBinaries are the amq binaries the AMQ dialog hook entries of
// the harness name run.
func dialogHookBinaries(name string) []string {
	var commands []string
	var re *regexp.Regexp
	switch name {
	case harness.Claude:
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		for _, event := range dialogguard.ClaudeEvents {
			found, _ := claude.MarkedHookCommands(home, event, wakeDialogHookMarker)
			commands = append(commands, found...)
		}
		re = dialogguard.ClaudeBinRe
	case harness.Codex:
		path, err := codexHooksPath()
		if err != nil {
			return nil
		}
		entries, _ := readCodexHookEntries(path)
		for _, list := range entries {
			for _, entry := range list {
				commands = append(commands, entry.Command)
			}
		}
		re = codexDialogHookBinRe
	case harness.Cursor:
		path, err := cursorHooksPath()
		if err != nil {
			return nil
		}
		for _, event := range cursorDialogHookEvents {
			found, _ := hookfile.MarkedCursorHookCommandsAt(path, event, wakeDialogHookMarker)
			commands = append(commands, found...)
		}
		re = cursorDialogHookBinRe
	default:
		return nil
	}
	var bins []string
	for _, command := range commands {
		if match := re.FindStringSubmatch(command); match != nil {
			if bin := strings.ReplaceAll(match[1], `'\''`, `'`); !slices.Contains(bins, bin) {
				bins = append(bins, bin)
			}
		}
	}
	return bins
}

// dialogGuardStamp names the current version of the files that decide the
// dialog guard of a harness: path, mtime and size of each.
func dialogGuardStamp(name string) string {
	var paths []string
	switch name {
	case harness.Claude:
		if home, err := os.UserHomeDir(); err == nil {
			paths = append(paths, claude.SettingsPath(home))
		}
	case harness.Codex:
		if path, err := codexHooksPath(); err == nil {
			paths = append(paths, path, filepath.Join(filepath.Dir(path), "config.toml"), codexRequirementsPath)
		}
	case harness.Cursor:
		if path, err := cursorHooksPath(); err == nil {
			paths = append(paths, path)
		}
	}
	var b strings.Builder
	for _, path := range paths {
		b.WriteString(path)
		if info, err := os.Stat(path); err == nil {
			fmt.Fprintf(&b, "\x00%d\x00%d", info.ModTime().UnixNano(), info.Size())
		}
		b.WriteByte(0)
	}
	return b.String()
}

// wakeDialogMarkerHarness is the harness that wrote a marker: its harness
// field, or Claude Code for a dialog hook marker, which names none. It is
// "" when the marker cannot be parsed.
func wakeDialogMarkerHarness(raw []byte) string {
	var marker wakeDialogMarker
	if json.Unmarshal(raw, &marker) != nil {
		return ""
	}
	if marker.Harness == "" && marker.Event != wakeDialogStartupEvent {
		return harness.Claude
	}
	return marker.Harness
}
