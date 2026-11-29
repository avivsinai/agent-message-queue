//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/update"
)

// inspectWakeHolds reads the same versioned entries and closure evidence as
// the wake, plus any active pi-bridge uncertain hold derived from existing
// on-disk bridge state (bridge.liveness, doorbell/*, inbox/new, .wake.lock).
// No file is written or retired by an inspection.
func inspectWakeHolds(root, handle string, now time.Time, view wakeHoldView) wakeHoldInspection {
	var out wakeHoldInspection
	base := fsq.AgentBase(root, handle)
	_, dialogErr := os.Lstat(filepath.Join(base, wakeDialogFileName))
	_, bridgeErr := os.Lstat(filepath.Join(base, "extensions", "pi-bridge", "bridge.liveness"))
	hasDialog := !errors.Is(dialogErr, os.ErrNotExist)
	hasBridge := !errors.Is(bridgeErr, os.ErrNotExist)
	if !hasDialog && !hasBridge {
		return out
	}
	dir, err := openExistingWakeAgentDir(root, handle)
	if err != nil {
		return out
	}
	defer func() { _ = dir.Close() }()
	seat := observeSeatWake(root, handle)
	typed := seat.live && seat.channel != wakeChannelNone && seat.mode != wakeInjectModeClaudeNative && !seat.attended
	if typed && !seat.recorded {
		settings, _ := coopWaitSettings(root, handle, wakeSettingsLayers{})
		typed = !settings.attended
	}
	if hasDialog {
		entries, err := readWakeDialogEntriesInDir(dir)
		if err != nil {
			entries = []wakeDialogEntry{{readErr: err}}
		}
		if len(entries) > 0 {
			name := ""
			for _, entry := range entries {
				if entry.readErr != nil || wakeDialogMarkerHarness(entry.raw) == "" {
					if identity, err := agentidentity.Read(root, handle); err == nil {
						name = identity.Harness
					}
					break
				}
			}
			out = inspectWakeDialogEntries(entries, name, root, handle, now, view)
			if !typed {
				out.delivery = nil
			} else if out.delivery != nil && seat.channel == wakeChannelHook {
				out.delivery.Transport = "typed_fallback"
			}
			if view == recipientHoldView && out.delivery != nil && out.delivery.Harness == harness.Claude && !coopWaitRuns(root, handle) {
				out.delivery.HookDelivery = "The held doorbell cannot be delivered without typing. Read the mail now: amq drain --me " + handle + " --for-turn."
				if out.delivery.Event == "PermissionRequest" && (seat.mode == wakeInjectModeRaw || seat.mode == wakeInjectModePaste) && !seat.attended && seat.channel == wakeChannelTyped && terminalSupportsHeldHook(entries) {
					out.delivery.HookDelivery = "The held doorbell cannot be delivered without typing. Arm the terminal waiter with amq wake config --me " + handle + " --hook-doorbell=true and end a turn in that session."
				}
			}
		}
	}
	if hasBridge && typed {
		if ph := inspectWakePiBridgeHold(root, handle, now); ph != nil {
			if out.delivery == nil || (ph.AgeSeconds != nil && (out.delivery.AgeSeconds == nil || *ph.AgeSeconds > *out.delivery.AgeSeconds)) {
				out.delivery = ph
			}
		}
	}
	out.startupWarning = !seat.live
	return out
}

// inspectWakePiBridgeHold derives an active R2 pi-bridge hold solely from
// existing on-disk facts: unread mail in inbox/new, bridge.liveness,
// doorbell/* (asks without results and running turn attestations), and the
// live wake lock's owner identity. No separate hold state file is needed.
func inspectWakePiBridgeHold(root, handle string, now time.Time) *wakeDeliveryHold {
	mailSince, hasMail := oldestUnreadInboxTime(root, handle)
	if !hasMail {
		return nil
	}
	lock := inspectWakeLock(canonicalWakeRoot(root), handle)
	owner := lock.Lock.Owner
	if owner != nil && owner.PID > 0 && owner.ProcessStart != "" && owner.BootID != "" {
		if state, _ := launch.InspectHolder(wakeOwnerHolder(*owner)); state == launch.LeaseStale {
			return nil // pi process exited
		}
	}
	live := inspectWakePiBridgeLiveness(root, handle, now)
	doorbellDir := filepath.Join(fsq.AgentBase(root, handle), "extensions", "pi-bridge", "doorbell")
	askSince, askHeld := inspectPiBridgeDoorbellHold(doorbellDir, live, now)

	held := false
	since := mailSince
	switch live.State {
	case piBridgeLivenessAbsent:
		return nil
	case piBridgeLivenessStale, piBridgeLivenessUnreadable, piBridgeLivenessIncompatible:
		held = true
	case piBridgeLivenessShutdown:
		// A clean shutdown while the recorded owner is still alive (e.g.
		// mid-reload) holds; without a live owner it is a shut-down seat.
		if owner != nil {
			held = true
		}
	case piBridgeLivenessLive:
		switch {
		case owner == nil || live.PID != owner.PID:
			held = true
		case owner.ProcessStart != "" && owner.BootID != "":
			if state, _ := launch.InspectHolder(wakeOwnerHolder(*owner)); state != launch.LeaseValid {
				held = true
			}
		}
		if !held && askHeld {
			held = true
			if !askSince.IsZero() && (since.IsZero() || askSince.Before(since)) {
				since = askSince
			}
		}
	}
	if !held {
		return nil
	}
	if !askSince.IsZero() && (since.IsZero() || askSince.Before(since)) {
		since = askSince
	}
	h := wakeDeliveryHold{
		Transport: "pi_bridge",
		Harness:   harness.Pi,
		Event:     "bridge_uncertain",
		Kind:      "pi_bridge",
		Source:    "bridge",
		Certainty: "open",
		Cause:     wakePiBridgeUncertainCause,
		Release:   "The pi turn ending, the bridge heartbeat recovering, or the seat restarting releases this hold.",
		Remedy:    "Run in that seat: amq drain --me " + handle + " --for-turn",
	}
	if !since.IsZero() && !since.After(now.Add(wakeDialogRecheck)) {
		age := max(int64(now.Sub(since).Seconds()), 0)
		h.AgeSeconds = &age
		h.OpenedAt = since.UTC().Format(time.RFC3339Nano)
	}
	return &h
}

func oldestUnreadInboxTime(root, handle string) (time.Time, bool) {
	newDir := filepath.Join(fsq.AgentInboxNew(root, handle))
	entries, err := os.ReadDir(newDir)
	if err != nil {
		return time.Time{}, false
	}
	var oldest time.Time
	found := false
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if !found || info.ModTime().Before(oldest) {
			oldest = info.ModTime()
			found = true
		}
	}
	return oldest, found
}

// inspectPiBridgeDoorbellHold inspects doorbell/ for an unresolved ask that
// proves mail is held on the bridge (withdrawn, failed, unreadable decision,
// non-queued busy refusal, expired undecided ask, or a running turn whose
// follow-up ask went unanswered).
func inspectPiBridgeDoorbellHold(doorbellDir string, live wakePiBridgeLiveness, now time.Time) (time.Time, bool) {
	entries, err := os.ReadDir(doorbellDir)
	if err != nil {
		return time.Time{}, false
	}
	var newestID string
	var newestMod time.Time
	hasRunningTurn := false
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".turn.json") {
			if keepWakePiBridgeTurnFile(filepath.Join(doorbellDir, name), now) {
				hasRunningTurn = true
			}
			continue
		}
		if !strings.HasSuffix(name, ".json") ||
			strings.HasSuffix(name, ".decision.json") ||
			strings.HasSuffix(name, ".result.json") ||
			strings.HasSuffix(name, ".cohort.json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !wakePiBridgeAttemptShape(id) {
			continue
		}
		if id > newestID {
			newestID = id
			if info, err := entry.Info(); err == nil {
				newestMod = info.ModTime()
			}
		}
	}
	if newestID == "" {
		return time.Time{}, false
	}
	if _, err := os.Stat(filepath.Join(doorbellDir, newestID+".result.json")); err == nil {
		return time.Time{}, false // result already landed
	}
	decision, reason, present := readWakePiBridgeDecisionState(doorbellDir, newestID)
	if !present {
		if wakePiBridgeRequestExpired(filepath.Join(doorbellDir, newestID+".json"), now) {
			return newestMod, true
		}
		if hasRunningTurn && live.BridgeRevision < wakePiBridgeBusyRevision {
			return newestMod, true
		}
		return time.Time{}, false
	}
	switch decision {
	case "claimed":
		return time.Time{}, false // healthy queued/in-flight claim
	case "refused":
		if strings.Contains(strings.ToLower(reason), "already queued") {
			return time.Time{}, false // healthy rev-9 queued doorbell
		}
		return newestMod, true
	case "withdrawn", "failed", "":
		return newestMod, true
	default:
		return time.Time{}, false
	}
}

// A handle and a version alone do not establish that a prompt belongs to a
// terminal that supports the opt-in. Match the marker to its live host record.
func terminalSupportsHeldHook(entries []wakeDialogEntry) bool {
	for _, e := range entries {
		var marker wakeDialogMarker
		if e.readErr != nil || json.Unmarshal(e.raw, &marker) != nil || marker.Host == nil || marker.SessionID == "" {
			continue
		}
		holder, err := launch.HolderOf(marker.Host.PID)
		if err != nil || holder != *marker.Host {
			continue
		}
		record, err := readClaudeSessionRecord(claudeConfigDir(), holder.PID)
		if err != nil || record.SessionID != marker.SessionID {
			continue
		}
		support, ok := harness.ClaudeRewakeEntrypoints[record.Entrypoint]
		cmp, valid := update.CompareVersions(support.MinVersion, record.Version)
		if ok && support.OptIn && valid && cmp <= 0 {
			return true
		}
	}
	return false
}

// inspectWakeDialogEntries reduces the canonical marker set to its oldest
// hold, while retaining the independent Startup projection for old clients.
func inspectWakeDialogEntries(entries []wakeDialogEntry, name, root, handle string, now time.Time, view wakeHoldView) wakeHoldInspection {
	var out wakeHoldInspection
	evidence := newWakeDialogEvidence(name)
	evidence.view = view
	read := newClaudeTranscriptReader()
	for _, entry := range entries {
		state, _ := evidence.entryState(entry, now, read, func(int) bool { return true })
		if state == wakeDialogClosed {
			continue
		}
		var m wakeDialogMarker
		valid := entry.readErr == nil && json.Unmarshal(entry.raw, &m) == nil && m.Schema == 1
		var since time.Time
		if entry.info != nil {
			since = entry.info.ModTime()
		}
		if valid && m.Event == wakeDialogStartupEvent && dialogguard.Name(m.Harness) == "" {
			m.Harness = name
		}
		if valid && m.Event == wakeDialogStartupEvent {
			out.startup = describeWakeStartupHold(root, handle, m, since, now)
		}
		if !valid {
			m = wakeDialogMarker{Harness: name}
			state = wakeDialogUnknown
		}
		h := describeDeliveryHold(m, state, since, now, handle)
		if m.Event == wakeDialogStartupEvent && out.startup != nil {
			h.Release = out.startup.Release
			if out.startup.Remedy != "" {
				h.Remedy = out.startup.Remedy
			}
		}
		if out.delivery == nil || (h.AgeSeconds != nil && (out.delivery.AgeSeconds == nil || *h.AgeSeconds > *out.delivery.AgeSeconds)) {
			out.delivery = &h
		}
	}
	return out
}

func describeDeliveryHold(m wakeDialogMarker, state wakeDialogState, since, now time.Time, handle string) wakeDeliveryHold {
	name := dialogguard.Name(m.Harness)
	if name == "" && (m.Event == "PermissionRequest" || m.Event == "PreToolUse") {
		name = harness.Claude
	}
	if name == "" {
		name = "unknown"
	}
	h := wakeDeliveryHold{Transport: "typed", Harness: name, Event: dialogguard.Name(m.Event), Tool: dialogguard.Name(m.Tool), Source: "main", Certainty: "open"}
	if m.AgentID != "" {
		h.Source = "child"
		h.AgentID = dialogguard.Name(m.AgentID)
	}
	if state == wakeDialogUnknown {
		h.Certainty = "unconfirmed"
	}
	if !since.IsZero() && !since.After(now.Add(wakeDialogRecheck)) {
		age := max(int64(now.Sub(since).Seconds()), 0)
		h.AgeSeconds = &age
		h.OpenedAt = since.UTC().Format(time.RFC3339Nano)
	}
	h.Kind, h.Cause, h.Release = deliveryHoldCause(m)
	if h.Harness == harness.Agy || h.Harness == harness.Pi {
		h.Release += " For this harness the wake also releases the marker after ten minutes."
	}
	if h.Kind == "unknown" {
		h.Source = "unknown"
		h.Certainty = "unconfirmed"
	}
	action := "Check the seat's terminal and resolve any pending prompt."
	if name == harness.Claude && m.Event == "PermissionRequest" && m.AgentID != "" {
		action = "A subagent of this session waits for a permission that may not be shown. In that session, stop the subagent or answer its request."
	}
	h.Remedy = action + " To read the mail now: amq drain --me " + handle + " --for-turn."
	return h
}

func deliveryHoldCause(m wakeDialogMarker) (kind, cause, release string) {
	tool := dialogguard.Bracket(m.Tool)
	switch {
	case m.Event == wakeDialogStartupEvent:
		screen := "a startup screen (harness unknown)"
		if name := dialogguard.Name(m.Harness); name != "" {
			screen = "the " + name + " startup screen"
		}
		return "startup", screen + dialogguard.Bracket(m.Kind), "Complete startup in the original session."
	case (m.Harness == "" || m.Harness == harness.Claude) && m.Event == "PermissionRequest":
		if m.AgentID != "" {
			return "permission", "a permission request of a subagent" + tool, "The subagent stopping, its own transcript proving the request ended, or the session ending releases this hold."
		}
		return "permission", "a permission request" + tool, "The main session's next prompt or stop, its own transcript proving the request ended, or the session ending releases this hold."
	case (m.Harness == "" || m.Harness == harness.Claude) && m.Event == "PreToolUse":
		return "tool_dialog", "a Claude Code dialog" + tool, "The matching tool result, the owning turn or subagent stopping, or the session ending releases this hold."
	case m.Harness == harness.Codex && m.Event == "PermissionRequest":
		return "permission", "a Codex permission request" + tool, "The turn stopping or being interrupted, the next submitted prompt, or the session ending or restarting releases this hold."
	case m.Harness == harness.Cursor && m.Event == "preToolUse":
		return "turn", "a Cursor tool turn" + tool, "The matching turn stopping or the session ending or starting releases this hold."
	case m.Harness == harness.Agy && agyTurnMarker(m):
		return "turn", "an Antigravity working turn", "The harness reporting done or idle, or exiting, releases this hold."
	case m.Harness == harness.Agy && (m.Kind == "permission" || m.Kind == "auth"):
		return m.Kind, "an Antigravity " + m.Kind + " prompt", "The harness reporting done or idle, or exiting, releases this hold."
	case m.Harness == harness.Pi && m.Event == "project_trust":
		return "project_trust", "a pi project trust prompt", "The pi session starting or shutting down releases this hold."
	case m.Harness == harness.Pi && m.Event == "ui_prompt":
		return "ui_prompt", "a pi extension prompt" + dialogguard.Bracket(m.Kind), "The extension prompt returning or the pi session starting or shutting down releases this hold."
	default:
		return "unknown", "an unconfirmed harness dialog", "The guard must report the dialog closed or the wake must obtain evidence that it ended."
	}
}
