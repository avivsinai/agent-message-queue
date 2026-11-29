//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/update"
)

// inspectWakeHolds reads the same versioned entries and closure evidence as
// the wake. No file is retired by an inspection.
func inspectWakeHolds(root, handle string, now time.Time, view wakeHoldView) wakeHoldInspection {
	var out wakeHoldInspection
	if _, err := os.Lstat(filepath.Join(fsq.AgentBase(root, handle), wakeDialogFileName)); errors.Is(err, os.ErrNotExist) {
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
	entries, err := readWakeDialogEntriesInDir(dir)
	if err != nil {
		entries = []wakeDialogEntry{{readErr: err}}
	}
	if len(entries) == 0 {
		return out
	}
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
	out.startupWarning = !seat.live
	return out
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
