package cli

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

// seatBackgroundFile records the latest Stop evidence that work remains in
// flight. A new session or prompt clears it; an idle-only event cannot erase
// that evidence without a fresh task list.
const seatBackgroundFile = ".seat-status-background"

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
	command := gate + hookfile.GuardAbsentBinary(bin, "", "--no-update-check coop hook seat-status") + " || true"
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
	Event            string            `json:"hook_event_name"`
	NotificationType string            `json:"notification_type"`
	BackgroundTasks  []json.RawMessage `json:"background_tasks"`
}

// writeClaudeSeatStatus applies one Claude hook payload to presence. The
// receiver is installed only by coop install-hooks --seat-status.
func writeClaudeSeatStatus(stdin io.Reader) error {
	var in claudeSeatStatusInput
	if err := json.NewDecoder(io.LimitReader(stdin, 1<<20)).Decode(&in); err != nil {
		return nil
	}
	root, me, _, err := coopHookContext()
	if err != nil || root == "" || me == "" {
		return err
	}
	if info, err := os.Stat(fsq.AgentBase(root, me)); err != nil || !info.IsDir() {
		return nil
	}
	switch in.Event {
	case "SessionStart", "UserPromptSubmit":
		if err := clearSeatBackground(root, me); err != nil {
			return err
		}
		if in.Event == "SessionStart" {
			_, err = presence.SetAutomaticStatus(root, me, "idle")
		} else {
			_, err = presence.SetAutomaticRunStart(root, me)
		}
		return err
	case "Notification":
		if in.NotificationType == "idle_prompt" {
			return writeClaudeSeatIdleUnlessBackground(root, me)
		}
	case "Stop":
		// Claude's Stop snapshot contains work still in flight. Keep its
		// generic shape: subagents and shell tasks use the same list.
		background := len(in.BackgroundTasks) > 0
		if err := writeSeatBackground(root, me, background); err != nil {
			return err
		}
		status := "idle"
		if background {
			status = "running"
		}
		_, err = presence.SetAutomaticStatus(root, me, status)
		return err
	case "StopFailure":
		return writeClaudeSeatIdleUnlessBackground(root, me)
	}
	return nil
}

func writeClaudeSeatIdleUnlessBackground(root, me string) error {
	_, err := os.Stat(seatBackgroundPath(root, me))
	switch {
	case err == nil:
		return nil
	case !os.IsNotExist(err):
		return err
	}
	_, err = presence.SetAutomaticStatus(root, me, "idle")
	return err
}

func seatBackgroundPath(root, me string) string {
	return filepath.Join(fsq.AgentBase(root, me), seatBackgroundFile)
}

func clearSeatBackground(root, me string) error {
	err := os.Remove(seatBackgroundPath(root, me))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func writeSeatBackground(root, me string, background bool) error {
	if !background {
		return clearSeatBackground(root, me)
	}
	_, err := fsq.WriteStateFile(root, filepath.Join("agents", me, seatBackgroundFile), []byte("{}\n"), 0o600)
	return err
}
