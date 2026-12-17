package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

const coopSeatStatusHookMarker = "AMQ_SEAT_STATUS_HOOK=1 "

var coopSeatStatusHookEvents = []string{"SessionStart", "UserPromptSubmit", "Stop", "Notification", "StopFailure"}

// Optional lifecycle events require a known Claude Code version. Claude
// 2.1.101 and earlier can ignore the whole settings file on an unknown event.
var seatStatusOptionalEventFloor = dialogguard.ClaudeVersion{2, 1, 78}

// coopSeatStatusHooks adds a separate owned chain, leaving the default co-op
// hooks and their commands byte-for-byte unchanged until explicitly requested.
func coopSeatStatusHooks(bin, store string, version dialogguard.ClaudeVersion, versionKnown bool) []hookfile.CommandHook {
	bound := func(env string) string { return `[ -e ` + shellQuote(store+"/") + `"${` + env + `-}".json ]` }
	gate := coopSeatStatusHookMarker + `[ -n "${AM_ME-}" ] || ` + bound(envClaudeSession) + ` || ` + bound(envClaudeHostSession) + ` || exit 0; `
	command := gate + hookfile.GuardAbsentBinary(bin, "", "--no-update-check coop hook seat-status --host-pid \"$PPID\"") + " >/dev/null || true"
	owns := func(command string) bool { return strings.HasPrefix(command, coopSeatStatusHookMarker) }
	hook := func(event, matcher string) hookfile.CommandHook {
		return hookfile.CommandHook{Event: event, Matcher: matcher, Marker: coopSeatStatusHookMarker, Command: command, Timeout: 2, Owns: owns}
	}
	hooks := []hookfile.CommandHook{
		hook("SessionStart", "startup|resume|clear"),
		hook("UserPromptSubmit", ""),
		hook("Stop", ""),
	}
	if versionKnown && version.AtLeast(seatStatusOptionalEventFloor) {
		hooks = append(hooks, hook("Notification", "idle_prompt"), hook("StopFailure", ""))
	}
	return hooks
}

type claudeSeatStatusInput struct {
	Event            string          `json:"hook_event_name"`
	SessionID        string          `json:"session_id"`
	AgentID          string          `json:"agent_id"`
	NotificationType string          `json:"notification_type"`
	BackgroundTasks  json.RawMessage `json:"background_tasks"`
}

// stopBackground distinguishes an explicit task list from absent, null or
// malformed optional evidence. Only an explicit list may replace known work.
func stopBackground(raw json.RawMessage) *bool {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	var tasks []json.RawMessage
	if err := json.Unmarshal(raw, &tasks); err != nil {
		return nil
	}
	background := len(tasks) > 0
	return &background
}

// claudeSeatStatusFence keeps native conversation IDs out of released
// presence and doctor JSON. An empty native ID stays empty.
func claudeSeatStatusFence(sessionID string) string {
	if sessionID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("claude\x00" + sessionID))
	return hex.EncodeToString(sum[:16])
}

// writeClaudeSeatStatus applies one Claude hook payload to activity. A real
// prompt clears finished; every other event preserves the manual status/note.
func writeClaudeSeatStatus(stdin io.Reader, hostPID int) error {
	var in claudeSeatStatusInput
	if err := json.NewDecoder(io.LimitReader(stdin, 1<<20)).Decode(&in); err != nil {
		return nil
	}
	if in.AgentID != "" {
		return nil
	}
	root, me, _, err := coopHookContext()
	if err != nil || root == "" || me == "" {
		return err
	}
	if !claudeSeatStatusHostAllowed(root, me, hostPID) {
		return nil
	}
	if info, err := os.Stat(fsq.AgentBase(root, me)); err != nil || !info.IsDir() {
		return nil
	}
	fence := claudeSeatStatusFence(in.SessionID)
	switch in.Event {
	case "SessionStart":
		_, err = presence.SetHookActivity(root, me, "idle", fence, new(bool), true)
	case "UserPromptSubmit":
		_, err = presence.SetHookActivity(root, me, "running", fence, new(bool), true)
	case "Notification":
		if in.NotificationType == "idle_prompt" {
			_, err = presence.SetHookActivity(root, me, "", fence, nil, false)
		}
	case "Stop":
		background := stopBackground(in.BackgroundTasks)
		state := "idle"
		if background != nil && *background {
			state = "running"
		}
		_, err = presence.SetHookActivity(root, me, state, fence, background, false)
	case "StopFailure":
		_, err = presence.SetHookActivity(root, me, "idle", fence, nil, false)
	}
	return err
}
