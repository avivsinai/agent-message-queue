package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/seatstatus"
)

const coopSeatStatusHookMarker = seatstatus.ClaudeHookMarker

var coopSeatStatusHookEvents = seatstatus.ClaudeHookEvents

func coopSeatStatusHooks(bin string, version dialogguard.ClaudeVersion, versionKnown bool) []hookfile.CommandHook {
	return seatstatus.ClaudeHooks(bin, seatstatus.ClaudeVersion(version), versionKnown)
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

// seatStatusFence keeps native conversation IDs out of released presence and
// doctor JSON. The provider prefix separates ID namespaces. An empty native ID
// stays empty.
func seatStatusFence(prefix, nativeID string) string {
	if nativeID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(prefix + "\x00" + nativeID))
	return hex.EncodeToString(sum[:16])
}

func claudeSeatStatusFence(sessionID string) string {
	return seatStatusFence("claude", sessionID)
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
