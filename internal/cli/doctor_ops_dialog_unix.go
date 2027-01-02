//go:build darwin || linux

package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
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
	// prompt writer (unknown), a Claude Code or Codex seat whose dialog
	// guard is off or not installed, or a Grok seat with no prompt marker.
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
// or Grok marker, or empty. No marker carries command text. The value is a NAME:
// only [A-Za-z0-9_.:-], at most dialogguard.NameMax characters; anything else reads empty
// (not cut, not escaped) so the row says "a prompt" with no bracket and no
// marker text reaches the JSON or the text row.
func dialogWhat(marker wakeDialogMarker) string {
	switch dialogHarnessName(marker.Harness) {
	case "", harness.Claude:
		// Claude Code dialog hooks write no harness.
		return dialogName(marker.Tool)
	case harness.Codex:
		return dialogName(marker.Tool)
	case harness.Pi, harness.Agy, harness.Grok:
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
// permission and auth, the kinds the Grok status relay holds for
// (grokStatus.holds), the coop exec Startup markers (a trust, update or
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
	case harness.Grok:
		return marker.Event == osc7501DialogEvent && slices.Contains(grokStatus.holds, marker.Kind)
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
	// What is the tool name, the pi prompt kind, or the agy or Grok kind;
	// empty when the marker names none.
	What string `json:"what,omitempty"`
	// PromptID is the waiting marker's lowercase canonical RFC 4122 UUID
	// prompt_id, when present and valid.
	PromptID string `json:"prompt_id,omitempty"`
	// SelfReviewStalled reports a Codex request that Codex is set to review
	// itself and that did not move on (codexSelfReview).
	SelfReviewStalled bool `json:"self_review_stalled,omitempty"`
}

// dialogAssessed says whether this harness's dialog state is measured at
// all: the marker writers of Claude Code, Codex, pi, agy, Grok and Cursor
// (Startup only) are. Any other or unknown harness (an empty identity
// harness is unknown) is not.
func dialogAssessed(name string) bool {
	switch dialogHarnessName(name) {
	case harness.Claude, harness.Codex, harness.Pi, harness.Agy, harness.Grok, harness.Cursor:
		return true
	}
	return false
}

// agentDialogState reads the agent's dialog markers through the wake's own
// inspection (wakeDialogEvidence at the recipient view, the same entry
// reader the wake and the held-delivery report use): the wake's close
// proofs — the startup release, the host-gone check, the transcript proof
// of an answered dialog, the guard's hold on markers that prove nothing —
// decide each marker's state exactly once. Doctor writes nothing, so a
// proven entry stays on disk and only reads closed. The board's own policy
// stays on top: the name mapping, which harnesses are assessed, which
// markers are prompts the owner must answer (dialogPromptMarker), and the
// none rules (a guardless Claude Code or Codex seat, a pi seat without a
// live bridge heartbeat, a markerless agy seat, a Grok seat, a guardless
// Cursor seat). A Grok prompt marker still on disk stays unconfirmed past
// the quiet hold unless its relay is proven gone, and an unreadable Grok
// marker stays unconfirmed at any age (retainedGrokPrompt).
// A Codex request that Codex reviews itself is no wait while
// codexSelfReview keeps it quiet.
// Fresh proves open; past the quiet hold the marker still exists, so the
// state is unconfirmed. What the wake holds, the board shows: an
// unprovable launch or an unmatched acknowledgement holds the wake, so it
// keeps its state here too — a suspected gap goes to the wake, not to a
// second classification.
func agentDialogState(root, handle, identityHarness string, now time.Time) opsAgentDialog {
	// One name for the whole read: the identity record may carry a launch
	// provider spelling, the markers a stable harness name, and both are
	// the same harness.
	identityHarness = dialogHarnessName(identityHarness)
	if !dialogAssessed(identityHarness) {
		// A harness:other identity must not hide a pi prompt on the seat
		// whose fresh, capable live bridge proves the pi dialog source.
		// This is the same live fact the pi none/not_assessed rule uses
		// below, not an inference from the mere pi marker on another seat.
		if live := inspectWakePiBridgeLiveness(root, handle, now); live.State == piBridgeLivenessLive || live.FreshLiveProcess {
			identityHarness = harness.Pi
		} else {
			return opsAgentDialog{State: dialogStateNotAssessed}
		}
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
	// The recipient's view: the wake holds a doorbell behind the marker
	// for the agent that must answer it, so what the doctor reads must
	// match what the wake's own delivery check reads. The zero view is
	// the owner's, so the view is set explicitly, never by omission.
	evidence := newWakeDialogEvidence(identityHarness)
	evidence.view = recipientHoldView
	read := newClaudeTranscriptReader()
	var open, unconfirmed *dialogWait
	uncertain := false
	sourceOn := false
	for _, entry := range entries {
		state, _ := evidence.entryState(entry, now, read, func(int) bool { return true })
		if state == wakeDialogClosed && retainedGrokPrompt(entry, identityHarness) {
			state = wakeDialogUnknown
		}
		if state == wakeDialogClosed {
			continue
		}
		var marker wakeDialogMarker
		if entry.readErr != nil || json.Unmarshal(entry.raw, &marker) != nil {
			uncertain = true
			continue
		}
		if !dialogPromptMarker(marker) {
			// A Cursor or other guard marker is the tool-call trace the
			// guard writes while the agent works: it is never a dialog
			// itself. Open or unknown, it proves the seat's dialog source
			// is on and nothing more — like the agy working marker, with
			// the source on it reads none; with the source off it proves
			// nothing the seat can be measured by. Never open, never
			// unconfirmed: otherwise every tool call would raise a may.
			if agyTurnMarker(marker) || state == wakeDialogOpen || state == wakeDialogUnknown {
				sourceOn = true
			}
			continue
		}
		review, stalledSince := codexSelfReview(marker, now)
		if review.quiet() {
			sourceOn = true
			continue
		}
		modTime := time.Time{}
		if entry.info != nil {
			modTime = entry.info.ModTime()
		}
		openedAt := modTime
		if t, err := time.Parse(time.RFC3339Nano, marker.OpenedAt); err == nil {
			openedAt = t
		} else if t, err := time.Parse(time.RFC3339, marker.OpenedAt); err == nil {
			openedAt = t
		}
		stalled := review == codexReviewStalled
		if stalled {
			openedAt = stalledSince
		}
		sum := &dialogWait{openedAt: openedAt, harness: marker.Harness, what: dialogWhat(marker), promptID: markerPromptID(marker), selfReviewStalled: stalled}
		if sum.harness == "" {
			sum.harness = identityHarness
		}
		if state == wakeDialogOpen {
			if open == nil || openedAt.Before(open.openedAt) {
				open = sum
			}
			continue
		}
		// Unknown (the guard off, or past the quiet hold): the marker
		// still exists, so it may still wait.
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
		// An exact live process and generation retain a long prompt beyond
		// the delivery marker bound. This changes diagnosis, not the wake.
		if wait, ok := retainedPiDialog(root, handle, now); ok {
			return wait.report(dialogStateUnconfirmed, now)
		}
		// Advisory-only evidence for a live non-terminal actionGate Buzz
		// dialog under extensions/pi-bridge/gate-dialogs/. Never touches
		// .wake.dialog and never triggers a wake delivery hold.
		if wait, ok := advisoryPiGateDialog(root, handle, now); ok {
			state := dialogStateOpen
			if now.Sub(wait.openedAt) > wakeDialogQuietHold {
				state = dialogStateUnconfirmed
			}
			return wait.report(state, now)
		}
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
	case identityHarness == harness.Grok:
		// The relay writes a marker only while a prompt is open and records
		// nowhere that Grok reports its status. So no marker is no proof
		// that no prompt is open, and a Grok seat never reads none.
		return opsAgentDialog{State: dialogStateNotAssessed, Harness: identityHarness}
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

// retainedGrokPrompt reports a Grok prompt marker that is still on disk and
// whose relay is not proven gone. Past the quiet hold the wake reads that
// marker closed, but unknown is not a close: another pid namespace or no
// recorded host may still wait. An unreadable marker on a Grok seat is
// unconfirmed at any age: a complete not_assessed read would end the notice.
// A killed relay leaves its marker; only a proven-gone host ends it here.
// Like retainedPiDialog, this changes diagnosis, not the wake.
func retainedGrokPrompt(entry wakeDialogEntry, identityHarness string) bool {
	var marker wakeDialogMarker
	if entry.readErr != nil || json.Unmarshal(entry.raw, &marker) != nil {
		return dialogHarnessName(identityHarness) == harness.Grok
	}
	if dialogHarnessName(marker.Harness) != harness.Grok || !dialogPromptMarker(marker) {
		return false
	}
	if marker.Host == nil {
		return true
	}
	state, _ := launch.InspectHolder(*marker.Host)
	return state != launch.LeaseStale
}

// markerPromptID returns the waiting marker's validated lowercase RFC 4122
// UUID prompt_id, or "".
func markerPromptID(marker wakeDialogMarker) string {
	if dialog.ValidPromptID(marker.PromptID) {
		return marker.PromptID
	}
	return ""
}

// dialogWait is one waiting prompt marker.
type dialogWait struct {
	openedAt time.Time
	harness  string
	what     string
	promptID string
	// selfReviewStalled is opsAgentDialog.SelfReviewStalled.
	selfReviewStalled bool
}

// report renders the wait as the doctor dialog object.
func (w *dialogWait) report(state string, now time.Time) opsAgentDialog {
	out := opsAgentDialog{
		State:    state,
		OpenedAt: w.openedAt.UTC().Format(time.RFC3339),
		Harness:  w.harness,
		What:     w.what,
		PromptID: w.promptID,

		SelfReviewStalled: w.selfReviewStalled,
	}
	age := now.Sub(w.openedAt).Seconds()
	if age < 0 {
		age = 0
	}
	out.AgeSeconds = &age
	return out
}

// retainedPiDialog carries a pi prompt past the wake's marker bound only
// while its exact process, generation and live open-prompt count still
// match. Stale or unreadable bridge evidence retains the existing none or
// not_assessed classification; it never invents an open dialog.
func retainedPiDialog(root, handle string, now time.Time) (dialogWait, bool) {
	live := inspectWakePiBridgeLiveness(root, handle, now)
	if live.State != piBridgeLivenessLive || live.OpenPrompts <= 0 {
		return dialogWait{}, false
	}
	status, _ := inspectPiBridgeProcessAlive(piBridgeProcessID{PID: live.PID, ProcessStart: live.ProcessStart})
	if status != piBridgeProcessAlive {
		return dialogWait{}, false
	}
	agentDir, err := openExistingWakeAgentDir(root, handle)
	if err != nil {
		return dialogWait{}, false
	}
	defer func() { _ = agentDir.Close() }()
	entries, err := readWakeDialogEntriesInDir(agentDir)
	if err != nil {
		return dialogWait{}, false
	}
	var oldest *dialogWait
	for _, entry := range entries {
		if entry.readErr != nil {
			continue
		}
		var marker wakeDialogMarker
		if json.Unmarshal(entry.raw, &marker) != nil {
			continue
		}
		if dialogHarnessName(marker.Harness) != harness.Pi ||
			(marker.Event != "ui_prompt" && marker.Event != "project_trust") ||
			marker.PID != live.PID || marker.SessionGeneration == "" ||
			marker.SessionGeneration != live.Generation {
			continue
		}
		openedAt, err := time.Parse(time.RFC3339, strings.TrimSpace(marker.OpenedAt))
		if err != nil || openedAt.After(now) {
			continue
		}
		wait := dialogWait{openedAt: openedAt, harness: harness.Pi, what: dialogName(marker.Kind), promptID: markerPromptID(marker)}
		if oldest == nil || openedAt.Before(oldest.openedAt) {
			oldest = &wait
		}
	}
	if oldest == nil {
		return dialogWait{}, false
	}
	return *oldest, true
}

const (
	piGateDialogsDir       = "gate-dialogs"
	maxAdvisoryGateEntries = 64
	maxAdvisoryGateBytes   = 16 * 1024
)

type piAdvisoryGateDialog struct {
	Schema            int    `json:"schema"`
	Harness           string `json:"harness"`
	Kind              string `json:"kind"`
	PromptID          string `json:"prompt_id"`
	DialogID          string `json:"dialog_id"`
	OpenedAt          string `json:"opened_at"`
	PID               int    `json:"pid"`
	ProcessStart      string `json:"process_start"`
	SessionGeneration string `json:"session_generation"`
	Root              string `json:"root"`
	Handle            string `json:"handle"`
}

func canonicalAdvisoryPath(path string) string {
	if path == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

// advisoryPiGateDialog reads advisory-only gate-dialogs/<prompt_id>.json
// records written by a live non-terminal pi actionGate invocation. Every record
// must match the live bridge's exact process, generation, root, and handle.
// This path is read by doctor --ops only and never holds wake delivery.
func advisoryPiGateDialog(root, handle string, now time.Time) (dialogWait, bool) {
	live := inspectWakePiBridgeLiveness(root, handle, now)
	if !live.FreshLiveProcess {
		return dialogWait{}, false
	}
	status, _ := inspectPiBridgeProcessAlive(piBridgeProcessID{PID: live.PID, ProcessStart: live.ProcessStart})
	if status != piBridgeProcessAlive {
		return dialogWait{}, false
	}
	dir := filepath.Join(fsq.AgentBase(root, handle), "extensions", "pi-bridge", piGateDialogsDir)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return dialogWait{}, false
	}
	f, err := os.Open(dir)
	if err != nil {
		return dialogWait{}, false
	}
	names, _ := f.Readdirnames(maxAdvisoryGateEntries)
	_ = f.Close()
	wantRoot := canonicalAdvisoryPath(root)
	var oldest *dialogWait
	for _, name := range names {
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(dir, name), maxAdvisoryGateBytes)
		if err != nil {
			continue
		}
		var rec piAdvisoryGateDialog
		if json.Unmarshal(raw, &rec) != nil {
			continue
		}
		if rec.Schema != 1 || dialogHarnessName(rec.Harness) != harness.Pi ||
			!dialog.ValidPromptID(rec.PromptID) || name != rec.PromptID+".json" ||
			rec.PID != live.PID || rec.SessionGeneration == "" ||
			rec.SessionGeneration != live.Generation ||
			(live.ProcessStart != "" && rec.ProcessStart != live.ProcessStart) ||
			rec.Handle != handle || canonicalAdvisoryPath(rec.Root) != wantRoot {
			continue
		}
		var openedAt time.Time
		if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(rec.OpenedAt)); err == nil {
			openedAt = t
		} else if t, err := time.Parse(time.RFC3339, strings.TrimSpace(rec.OpenedAt)); err == nil {
			openedAt = t
		} else {
			continue
		}
		if openedAt.After(now) {
			continue
		}
		wait := dialogWait{openedAt: openedAt, harness: harness.Pi, what: dialogName(rec.Kind), promptID: rec.PromptID}
		if oldest == nil || openedAt.Before(oldest.openedAt) {
			oldest = &wait
		}
	}
	if oldest == nil {
		return dialogWait{}, false
	}
	return *oldest, true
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
	if a.Dialog.SelfReviewStalled {
		age += ", Codex is set to review it itself but nothing moved"
	}
	if a.Dialog.State == dialogStateUnconfirmed {
		return ", dialog unconfirmed" + what + age
	}
	return ", dialog open" + what + age
}
