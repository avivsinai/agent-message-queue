//go:build darwin || linux

package cli

import (
	"encoding/json"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// The dialog facts doctor --ops reports per agent, read through the same
// reader the running wake uses (readWakeDialogEntriesInDir and the wake's
// own classification), so the board never opens a file under a queue root:
// the board's AMQ source reads the object through the CLI output and turns
// it into the seat_waits_on_dialog floor problem and the owner item.

// The values of the doctor dialog object's state field.
const (
	// dialogStateOpen is a marker that proves a prompt a person must
	// answer at that terminal, fresh by the wake's own classification.
	dialogStateOpen = "open"
	// dialogStateUnconfirmed is a marker that still exists and proves a
	// prompt but is older than the wake's quiet hold. The quiet hold is
	// the wake's rule for holding input, not a close proof: the board
	// reports may still wait, with the age from opened_at.
	dialogStateUnconfirmed = "unconfirmed"
	// dialogStateNone is a seat whose dialog guard is on and holds no
	// marker.
	dialogStateNone = "none"
	// dialogStateNotAssessed says nothing was measured: a harness with no
	// prompt writer (grok, unknown), a Cursor seat (its marker opens on
	// every tool call, so it proves nothing), or a Claude Code or Codex
	// seat whose dialog guard is off or not installed.
	dialogStateNotAssessed = "not_assessed"
)

// dialogWhat is the what field: the tool name of a prompt marker (Claude
// Code AskUserQuestion, ExitPlanMode or a permission; Codex
// PermissionRequest), the prompt kind of a pi marker, the kind of an agy
// marker, or empty. No marker carries command text.
func dialogWhat(marker wakeDialogMarker) string {
	switch marker.Harness {
	case "", launch.ClaudeProvider:
		// Claude Code dialog hooks write no harness.
		return marker.Tool
	case launch.CodexProvider:
		return marker.Tool
	case harness.Pi, harness.Agy:
		return marker.Kind
	}
	return ""
}

// opsAgentDialogFor fills one agent row's Dialog field. A non-prompt tool
// event (a Cursor or agy working marker proves nothing about a prompt) is
// not assessed; for the rest the state is agentDialogState's.
func opsAgentDialogFor(agent *opsAgent, root, handle string, now time.Time) *opsAgentDialog {
	harness := ""
	if agent.agentRegistrationJSON.Identity != nil {
		harness = agent.agentRegistrationJSON.Identity.Harness
	}
	out := agentDialogState(root, handle, harness, now)
	return &out
}

// dialogPromptMarker reports a marker whose event proves a prompt a person
// must answer at that terminal: Claude Code PermissionRequest and the
// PreToolUse of the AskUserQuestion and ExitPlanMode dialogs, Codex
// PermissionRequest turn markers, pi ui_prompt and project_trust, agy
// permission and auth, and the coop exec Startup markers (a trust, update
// or hook-review screen before the first turn). Not a prompt: an agy
// working marker (a busy turn, never a dialog) and every Cursor marker.
func dialogPromptMarker(marker wakeDialogMarker) bool {
	switch marker.Harness {
	case "", launch.ClaudeProvider:
		// Claude Code dialog hooks write no harness.
		switch marker.Event {
		case wakeDialogStartupEvent, "PermissionRequest", "PreToolUse":
			return true
		}
		return false
	case launch.CodexProvider:
		return marker.Event == wakeDialogStartupEvent || marker.Event == "PermissionRequest"
	case harness.Pi:
		return marker.Event == "ui_prompt" || marker.Event == "project_trust"
	case harness.Agy:
		return marker.Kind == "permission" || marker.Kind == "auth"
	}
	return false
}

// opsAgentDialog is the per-agent dialog object of doctor --ops --json.
type opsAgentDialog struct {
	// State is open, unconfirmed, none or not_assessed.
	State string `json:"state"`
	// OpenedAt is the earliest waiting prompt marker's opened_at,
	// RFC 3339; empty when no marker waits.
	OpenedAt string `json:"opened_at,omitempty"`
	// AgeSeconds is now minus OpenedAt; absent without OpenedAt.
	AgeSeconds *float64 `json:"age_seconds,omitempty"`
	// Harness is the marker's harness, or the seat's when the marker
	// names none (Claude Code hooks write none).
	Harness string `json:"harness,omitempty"`
	// What is the tool name, the pi prompt kind or the agy kind; empty
	// when the marker names none.
	What string `json:"what,omitempty"`
}

// dialogAssessed says whether this harness's dialog state is measured at
// all: the marker writers of Claude Code, Codex, pi and agy are. Cursor is
// never assessed, and neither is any other or unknown harness (an empty
// identity harness is unknown).
func dialogAssessed(name string) bool {
	switch name {
	case launch.ClaudeProvider, launch.CodexProvider, harness.Pi, harness.Agy:
		return true
	}
	return false
}

// agentDialogState reads the agent's dialog markers through the canonical
// reader and reduces them to the reported state, oldest waiting prompt
// marker first. The wake's classification (classifyWakeDialogMarker)
// decides open: fresh proves open; past the quiet hold the marker still
// exists, so the state is unconfirmed. A marker that cannot be read, and a
// non-prompt marker that still holds the wake's input, also read
// unconfirmed: uncertain state fails toward may still wait. none needs the
// guard on for Claude Code and Codex (an off guard means a marker nothing
// would close was never guarded); pi and agy write markers only through
// their own opt-ins, so no marker there reads none.
func agentDialogState(root, handle, identityHarness string, now time.Time) opsAgentDialog {
	if !dialogAssessed(identityHarness) {
		return opsAgentDialog{State: dialogStateNotAssessed}
	}
	agentDir, err := openExistingWakeAgentDir(root, handle)
	if err != nil {
		// No mailbox directory: nothing to assess.
		return opsAgentDialog{State: dialogStateNotAssessed}
	}
	defer func() { _ = agentDir.Close() }()
	entries, readErr := readWakeDialogEntriesInDir(agentDir)
	if readErr != nil {
		// The directory is no longer canonical: uncertain state.
		return opsAgentDialog{State: dialogStateUnconfirmed, Harness: identityHarness}
	}
	guard := dialogGuardEnabled(identityHarness)
	var open, unconfirmed *dialogWait
	uncertain := false
	startup := startupDialogCache{}
	for _, entry := range entries {
		if entry.readErr != nil {
			uncertain = true
			continue
		}
		var marker wakeDialogMarker
		if json.Unmarshal(entry.raw, &marker) != nil {
			uncertain = true
			continue
		}
		if startupDialogClosed(entry.raw, &startup) {
			continue
		}
		modTime := time.Time{}
		if entry.info != nil {
			modTime = entry.info.ModTime()
		}
		state, _ := classifyWakeDialogMarker(modTime, true, nil, now)
		if !dialogPromptMarker(marker) {
			// A busy-turn or guard marker holds the wake's input while
			// it is fresh and the guard is on, but it is never a prompt
			// the owner must answer. Past the quiet hold it is uncertain
			// state again: it may hide a prompt whose close never fired.
			if state == wakeDialogUnknown || state == wakeDialogOpen && guard {
				uncertain = true
			}
			continue
		}
		openedAt := modTime
		if t, err := time.Parse(time.RFC3339Nano, marker.OpenedAt); err == nil {
			openedAt = t
		} else if t, err := time.Parse(time.RFC3339, marker.OpenedAt); err == nil {
			openedAt = t
		}
		sum := &dialogWait{openedAt: openedAt, harness: marker.Harness, what: dialogWhat(marker)}
		if sum.harness == "" {
			sum.harness = identityHarness
		}
		if state == wakeDialogOpen {
			if open == nil || openedAt.Before(open.openedAt) {
				open = sum
			}
			continue
		}
		// Past the quiet hold or in the future: the marker still exists,
		// so it may still wait.
		if unconfirmed == nil || openedAt.Before(unconfirmed.openedAt) {
			unconfirmed = sum
		}
	}
	switch {
	case open != nil:
		return open.report(dialogStateOpen, now)
	case unconfirmed != nil:
		return unconfirmed.report(dialogStateUnconfirmed, now)
	case uncertain:
		return opsAgentDialog{State: dialogStateUnconfirmed, Harness: identityHarness}
	case (identityHarness == launch.ClaudeProvider || identityHarness == launch.CodexProvider) && !guard:
		return opsAgentDialog{State: dialogStateNotAssessed, Harness: identityHarness}
	}
	return opsAgentDialog{State: dialogStateNone, Harness: identityHarness}
}

// dialogWait is one waiting prompt marker.
type dialogWait struct {
	openedAt time.Time
	harness  string
	what     string
}

// report renders the wait as the doctor dialog object.
func (w *dialogWait) report(state string, now time.Time) opsAgentDialog {
	out := opsAgentDialog{
		State:    state,
		OpenedAt: w.openedAt.UTC().Format(time.RFC3339),
		Harness:  w.harness,
		What:     w.what,
	}
	age := now.Sub(w.openedAt).Seconds()
	if age < 0 {
		age = 0
	}
	out.AgeSeconds = &age
	return out
}

// dialogRowNote is the dialog part of an agent's ops text row, only when a
// prompt waits or may wait.
func dialogRowNote(a opsAgent, now time.Time) string {
	if a.Dialog == nil {
		return ""
	}
	switch a.Dialog.State {
	case dialogStateOpen, dialogStateUnconfirmed:
	default:
		return ""
	}
	what := ""
	if a.Dialog.What != "" {
		what = " (" + a.Dialog.What + ")"
	}
	age := ""
	if a.Dialog.OpenedAt != "" {
		if t, err := time.Parse(time.RFC3339, a.Dialog.OpenedAt); err == nil {
			age = ", opened " + now.Sub(t).Round(time.Second).String() + " ago"
		}
	}
	if a.Dialog.State == dialogStateUnconfirmed {
		return ", dialog unconfirmed" + what + age
	}
	return ", dialog open" + what + age
}
