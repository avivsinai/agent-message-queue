package seatstatus

import (
	"encoding/json"
	"testing"
)

func TestClaudeSettingsJSONContainsOnlyHooks(t *testing.T) {
	const bin = "/opt/amq bin/amq"
	raw, err := ClaudeSettingsJSON(bin, ClaudeVersion{2, 1, 78}, true)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &top); err != nil {
		t.Fatal(err)
	}
	if len(top) != 1 || top["hooks"] == nil {
		t.Fatalf("top-level settings = %s", raw)
	}
	var hooks map[string][]json.RawMessage
	if err := json.Unmarshal(top["hooks"], &hooks); err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "Stop", "Notification", "StopFailure"} {
		if len(hooks[event]) != 1 {
			t.Errorf("%s entries = %d", event, len(hooks[event]))
		}
	}
	again, err := ClaudeSettingsJSON(bin, ClaudeVersion{2, 1, 78}, true)
	if err != nil || again != raw {
		t.Fatalf("settings are not deterministic: %v", err)
	}

}

func TestClaudeInlineHooksExactJSON(t *testing.T) {
	got, err := ClaudeSettingsJSON("/opt/amq bin/amq", ClaudeVersion{2, 1, 78}, true)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"hooks":{"Notification":[{"matcher":"idle_prompt","hooks":[{"type":"command","command":"AMQ_SEAT_STATUS_HOOK=1 [ \"${AMQ_SEAT_STATUS-1}\" != 0 ] || exit 0; [ -n \"${AM_ME-}\" ] || [ -e \"${HOME-}/.amq/claude-sessions/sessions/${CLAUDE_CODE_SESSION_ID-}.json\" ] || [ -e \"${HOME-}/.amq/claude-sessions/sessions/${CLAUDE_CODE_HOST_SESSION_ID-}.json\" ] || exit 0; [ ! -e '/opt/amq bin/amq' ] || '/opt/amq bin/amq' --no-update-check coop hook seat-status --host-pid \"$PPID\" \u003e/dev/null || true","timeout":2}]}],"SessionStart":[{"matcher":"startup|resume|clear","hooks":[{"type":"command","command":"AMQ_SEAT_STATUS_HOOK=1 [ \"${AMQ_SEAT_STATUS-1}\" != 0 ] || exit 0; [ -n \"${AM_ME-}\" ] || [ -e \"${HOME-}/.amq/claude-sessions/sessions/${CLAUDE_CODE_SESSION_ID-}.json\" ] || [ -e \"${HOME-}/.amq/claude-sessions/sessions/${CLAUDE_CODE_HOST_SESSION_ID-}.json\" ] || exit 0; [ ! -e '/opt/amq bin/amq' ] || '/opt/amq bin/amq' --no-update-check coop hook seat-status --host-pid \"$PPID\" \u003e/dev/null || true","timeout":2}]}],"Stop":[{"hooks":[{"type":"command","command":"AMQ_SEAT_STATUS_HOOK=1 [ \"${AMQ_SEAT_STATUS-1}\" != 0 ] || exit 0; [ -n \"${AM_ME-}\" ] || [ -e \"${HOME-}/.amq/claude-sessions/sessions/${CLAUDE_CODE_SESSION_ID-}.json\" ] || [ -e \"${HOME-}/.amq/claude-sessions/sessions/${CLAUDE_CODE_HOST_SESSION_ID-}.json\" ] || exit 0; [ ! -e '/opt/amq bin/amq' ] || '/opt/amq bin/amq' --no-update-check coop hook seat-status --host-pid \"$PPID\" \u003e/dev/null || true","timeout":2}]}],"StopFailure":[{"hooks":[{"type":"command","command":"AMQ_SEAT_STATUS_HOOK=1 [ \"${AMQ_SEAT_STATUS-1}\" != 0 ] || exit 0; [ -n \"${AM_ME-}\" ] || [ -e \"${HOME-}/.amq/claude-sessions/sessions/${CLAUDE_CODE_SESSION_ID-}.json\" ] || [ -e \"${HOME-}/.amq/claude-sessions/sessions/${CLAUDE_CODE_HOST_SESSION_ID-}.json\" ] || exit 0; [ ! -e '/opt/amq bin/amq' ] || '/opt/amq bin/amq' --no-update-check coop hook seat-status --host-pid \"$PPID\" \u003e/dev/null || true","timeout":2}]}],"UserPromptSubmit":[{"hooks":[{"type":"command","command":"AMQ_SEAT_STATUS_HOOK=1 [ \"${AMQ_SEAT_STATUS-1}\" != 0 ] || exit 0; [ -n \"${AM_ME-}\" ] || [ -e \"${HOME-}/.amq/claude-sessions/sessions/${CLAUDE_CODE_SESSION_ID-}.json\" ] || [ -e \"${HOME-}/.amq/claude-sessions/sessions/${CLAUDE_CODE_HOST_SESSION_ID-}.json\" ] || exit 0; [ ! -e '/opt/amq bin/amq' ] || '/opt/amq bin/amq' --no-update-check coop hook seat-status --host-pid \"$PPID\" \u003e/dev/null || true","timeout":2}]}]}}`
	if got != want {
		t.Fatalf("inline settings = %s, want %s", got, want)
	}
}

func TestValidateClaudeSettingsJSONAcceptsGeneratedHooks(t *testing.T) {
	for _, version := range []string{"2.1.77", "2.1.101"} {
		raw, err := ClaudeSettingsJSONForRelease("/tmp/it's/amq", version)
		if err != nil {
			t.Fatal(err)
		}
		if err := ValidateClaudeSettingsJSON(raw); err != nil {
			t.Fatalf("version %s: %v", version, err)
		}
	}
}
