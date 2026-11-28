//go:build darwin || linux

package cli

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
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
	// prompt writer (grok, unknown), or a Claude Code or Codex seat whose
	// dialog guard is off or not installed.
	dialogStateNotAssessed = "not_assessed"
)

// dialogHarnessName maps a name to its one stable harness name through the
// product's own tables: a launch provider spelling (launch.HarnessForProvider,
// what launch.json and older records store) or a stable harness name
// (harness.Lookup, what coop exec records and the dialog hooks write). No
// second list of spellings lives here: both readings land on the same name,
// so "cursor-agent" and "cursor" are one harness everywhere below.
func dialogHarnessName(name string) string {
	if h := launch.HarnessForProvider(name); h != harness.Other {
		return h
	}
	if facts := harness.Lookup(name); facts.Name != harness.Other {
		return facts.Name
	}
	return name
}

// dialogWhat is the what field: the tool name of a prompt marker (Claude
// Code AskUserQuestion, ExitPlanMode or a permission; Codex
// PermissionRequest), the prompt kind of a pi marker, the kind of an agy
// marker, or empty. No marker carries command text. The value is a NAME:
// only [A-Za-z0-9_.:-], at most 64 characters; anything else reads empty
// (not cut, not escaped) so the row says "a prompt" with no bracket and no
// marker text reaches the JSON or the text row.
func dialogWhat(marker wakeDialogMarker) string {
	switch dialogHarnessName(marker.Harness) {
	case "", harness.Claude:
		// Claude Code dialog hooks write no harness.
		return dialogName(marker.Tool)
	case harness.Codex:
		return dialogName(marker.Tool)
	case harness.Pi, harness.Agy:
		return dialogName(marker.Kind)
	}
	return ""
}

// dialogName takes a marker value through the shared name rule of the
// marker's owner (internal/dialogguard): the same check doctor, the wake
// and the board apply, so a value that fails it shows as no bracket
// everywhere.
func dialogName(value string) string { return dialogguard.Name(value) }

// opsAgentDialogFor fills one agent row's Dialog field from the seat's
// dialog state read through the wake's own reader. A harness whose dialog
// source cannot be measured reads not_assessed; see agentDialogState.
func opsAgentDialogFor(agent *opsAgent, root, handle string, now time.Time) *opsAgentDialog {
	harness := ""
	if agent.Identity != nil {
		harness = agent.Identity.Harness
	}
	out := agentDialogState(root, handle, harness, now)
	return &out
}

// dialogPromptMarker reports a marker whose event proves a prompt a person
// must answer at that terminal: Claude Code PermissionRequest and the
// PreToolUse of the AskUserQuestion and ExitPlanMode dialogs, Codex
// PermissionRequest turn markers, pi ui_prompt and project_trust, agy
// permission and auth, the coop exec Startup markers (a trust, update or
// hook-review screen before the first turn) and a Cursor Startup marker
// (Cursor's trust and sandbox prompts before the first turn, released only
// by the Cursor dialog hook: Cursor queues a prompt during an approval, so
// its other markers prove nothing). Not a prompt: an agy working marker (a
// busy turn, never a dialog) and every other Cursor marker.
func dialogPromptMarker(marker wakeDialogMarker) bool {
	switch dialogHarnessName(marker.Harness) {
	case "", harness.Claude:
		// Claude Code dialog hooks write no harness.
		switch marker.Event {
		case wakeDialogStartupEvent, "PermissionRequest", "PreToolUse":
			return true
		}
		return false
	case harness.Codex:
		return marker.Event == wakeDialogStartupEvent || marker.Event == "PermissionRequest"
	case harness.Pi:
		return marker.Event == "ui_prompt" || marker.Event == "project_trust"
	case harness.Agy:
		return marker.Kind == "permission" || marker.Kind == "auth"
	case harness.Cursor:
		return marker.Event == wakeDialogStartupEvent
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
// all: the marker writers of Claude Code, Codex, pi, agy and Cursor
// (Startup only) are. Any other or unknown harness (an empty identity
// harness is unknown) is not.
func dialogAssessed(name string) bool {
	switch dialogHarnessName(name) {
	case harness.Claude, harness.Codex, harness.Pi, harness.Agy, harness.Cursor:
		return true
	}
	return false
}

// agentDialogState reads the agent's dialog markers through the canonical
// reader and reduces them to the reported state, oldest waiting prompt
// marker first. The wake's close proofs decide open, not the marker's age
// alone: a Claude Code marker whose transcript proves its dialog answered
// (claudeDialogProof.answered, read-only), whose recorded host or launch
// process is proven gone (launch.InspectHolder, read-only), or whose native
// startup acknowledgement matches (claudeNativeReadyCloses, read-only)
// reads closed exactly as the wake reads it. What the wake applies by
// writing (removeWakeDialogEntryVersion) doctor cannot: a proven-gone
// marker stays on disk and its state is read from the same proofs without
// removing anything. Fresh proves open; past the quiet hold the marker
// still exists, so the state is unconfirmed. A marker that cannot be read,
// and a non-prompt marker that still holds the wake's input, also read
// unconfirmed: uncertain state fails toward may still wait. none needs a
// positive fact that the seat's dialog source is on: for Claude Code and
// Codex the guard's installed check; for pi the bridge heartbeat the wake
// itself reads (readWakePiBridgeLiveness, fresh within its bound); for agy
// no liveness fact exists the wake keeps on disk, so a markerless agy seat
// reads not_assessed unless a working marker proves the relay on; a marker
// that proves a prompt (Codex with the guard off, pi, agy) still reads what
// it proves.
func agentDialogState(root, handle, identityHarness string, now time.Time) opsAgentDialog {
	// One name for the whole read: the identity record may carry a launch
	// provider spelling, the markers a stable harness name, and both are
	// the same harness.
	identityHarness = dialogHarnessName(identityHarness)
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
	sourceOn := false
	startup := startupDialogCache{}
	read := newClaudeTranscriptReader()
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
		// The wake's host-gone close, read-only: the same proof
		// (launch.InspectHolder) the wake applies before it removes the
		// marker. doctor cannot call removeWakeDialogEntryVersion (a
		// write), so the marker stays on disk; the state still reads
		// closed, which is the fact the board needs.
		if _, gone := wakeDialogHostGone(entry.raw); gone {
			continue
		}
		// The wake's launch-gone close, read-only: the same proof the wake
		// applies before it removes a Codex or Cursor launch marker. The
		// marker stays on disk and reads closed.
		if _, gone := wakeDialogLaunchGone(entry.raw); gone {
			continue
		}
		// The wake's native-ready close, read-only: the same proof
		// (claudeNativeReadyCloses) the wake's notifier reads before it
		// would deliver. A matching acknowledgement the launched session's
		// own SessionStart or prompt hook wrote closes the marker; doctor
		// removes nothing.
		if marker.Kind == claudeNativeStartupKind && marker.SessionID != "" && marker.Launch != nil &&
			claudeNativeReadyCloses(agentDir, marker.SessionID, *marker.Launch) {
			continue
		}
		// The wake's answered close, read-only: the same transcript proof
		// (claudeDialogAnswered) the wake applies before it removes the
		// marker. The proof stays positive-only: an unreadable transcript
		// proves nothing, and the marker keeps aging below.
		if entry.info != nil && proofAnswered(marker, entry.raw, entry.info.ModTime(), read) {
			continue
		}
		modTime := time.Time{}
		if entry.info != nil {
			modTime = entry.info.ModTime()
		}
		state, _ := classifyWakeDialogMarker(modTime, true, nil, now)
		if !dialogPromptMarker(marker) {
			// An agy working marker is a running turn, never a dialog, at
			// any age: it proves the seat's dialog source is on and hides
			// nothing (the relay rewrites it for each state), so it is
			// neither a wait nor uncertain state. A Cursor or other guard
			// marker holds the wake's input while it is fresh and the
			// guard is on, but past the quiet hold it is uncertain again:
			// it may hide a prompt whose close never fired.
			if agyTurnMarker(marker) {
				sourceOn = true
				continue
			}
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
	// A marker that proves a prompt wins over a missing guard: the
	// marker is the proof the prompt showed, the guard only gates the
	// markers that prove nothing.
	case (identityHarness == harness.Claude || identityHarness == harness.Codex) && !guard && !sourceOn:
		return opsAgentDialog{State: dialogStateNotAssessed, Harness: identityHarness}
	case identityHarness == harness.Pi:
		// none needs the seat's dialog source ON: the wake's own read of
		// the pi bridge heartbeat (readWakePiBridgeLiveness, fresh inside
		// wakePiBridgeHeartbeatMaxAge). A pi seat without a live bridge is
		// not measured.
		if liveness, ok := readWakePiBridgeLiveness(root, handle, now); !ok || !liveness.Doorbell {
			return opsAgentDialog{State: dialogStateNotAssessed, Harness: identityHarness}
		}
		return opsAgentDialog{State: dialogStateNone, Harness: identityHarness}
	case identityHarness == harness.Agy:
		// The relay's status is a terminal stream the wake watches live,
		// and doctor cannot read it back: the wake keeps no agy liveness
		// file. A working marker (seen above) proves the relay is on;
		// no marker and no such fact reads not measured.
		if !sourceOn {
			return opsAgentDialog{State: dialogStateNotAssessed, Harness: identityHarness}
		}
		return opsAgentDialog{State: dialogStateNone, Harness: identityHarness}
	case identityHarness == harness.Cursor:
		// Cursor's other markers open on every tool call, so a markerless
		// Cursor seat reads none only with its dialog guard on: the same
		// fact a Claude Code or Codex none needs.
		if !guard {
			return opsAgentDialog{State: dialogStateNotAssessed, Harness: identityHarness}
		}
		return opsAgentDialog{State: dialogStateNone, Harness: identityHarness}
	}
	return opsAgentDialog{State: dialogStateNone, Harness: identityHarness}
}

// proofAnswered is the wake's transcript close proof, read-only: a Claude
// Code marker whose transcript proves its dialog answered reads closed,
// exactly as the wake closes it before it would remove the marker. The
// proof never removes anything and never reads a file a second way: it is
// the wake's own claudeDialogProof through the shared per-check reader.
func proofAnswered(marker wakeDialogMarker, raw []byte, modTime time.Time, read claudeTranscriptReader) bool {
	proof := claudeDialogProof{}
	return proof.answered(raw, modTime, read)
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
	// The same seconds form the presence row prints (doctor.go's
	// "%.0fs ago"), the one age form doctor's rows share.
	age := ""
	if a.Dialog.OpenedAt != "" {
		if t, err := time.Parse(time.RFC3339, a.Dialog.OpenedAt); err == nil {
			age = fmt.Sprintf(", opened %.0fs ago", now.Sub(t).Seconds())
		}
	}
	if a.Dialog.State == dialogStateUnconfirmed {
		return ", dialog unconfirmed" + what + age
	}
	return ", dialog open" + what + age
}
