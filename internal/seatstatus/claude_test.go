package seatstatus

import (
	"encoding/json"
	"os/exec"
	"strings"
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

	for _, tc := range []struct {
		name    string
		version ClaudeVersion
		known   bool
	}{
		{name: "older", version: ClaudeVersion{2, 1, 77}, known: true},
		{name: "unknown", known: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := ClaudeSettingsJSON(bin, tc.version, tc.known)
			if err != nil {
				t.Fatal(err)
			}
			var settings struct {
				Hooks map[string][]json.RawMessage `json:"hooks"`
			}
			if err := json.Unmarshal([]byte(raw), &settings); err != nil {
				t.Fatal(err)
			}
			if len(settings.Hooks) != 3 || settings.Hooks["Notification"] != nil || settings.Hooks["StopFailure"] != nil {
				t.Fatalf("unsupported optional events leaked: %s", raw)
			}
		})
	}
}

func TestClaudeInlineHookGateAndShellQuoting(t *testing.T) {
	hooks := ClaudeInlineHooks("/opt/amq bin/amq", ClaudeVersion{2, 1, 78}, true)
	for _, hook := range hooks {
		for _, part := range []string{"${AM_ME-}", "${AMQ_SEAT_STATUS-1}", `--host-pid "$PPID"`, `'/opt/amq bin/amq'`, ">/dev/null"} {
			if !strings.Contains(hook.Command, part) {
				t.Errorf("%s command lacks %q: %s", hook.Event, part, hook.Command)
			}
		}
		if strings.Contains(hook.Command, "CLAUDE_CODE_SESSION_ID") || strings.Contains(hook.Command, "CLAUDE_CODE_HOST_SESSION_ID") {
			t.Errorf("inline gate admits a binding-file session: %s", hook.Command)
		}
		if err := exec.Command("/bin/sh", "-n", "-c", hook.Command).Run(); err != nil {
			t.Errorf("%s command is not valid shell: %v", hook.Event, err)
		}
	}
}

func TestValidateClaudeSettingsJSONAcceptsOnlyGeneratedHooks(t *testing.T) {
	for _, version := range []string{"2.1.77", "2.1.101"} {
		raw, err := ClaudeSettingsJSONForRelease("/tmp/it's/amq", version)
		if err != nil {
			t.Fatal(err)
		}
		if err := ValidateClaudeSettingsJSON(raw); err != nil {
			t.Fatalf("version %s: %v", version, err)
		}
		mutated := strings.Replace(raw, "coop hook seat-status", "coop hook wait", 1)
		if err := ValidateClaudeSettingsJSON(mutated); err == nil {
			t.Fatalf("version %s accepted an arbitrary hook", version)
		}
	}
	for _, raw := range []string{
		`{"permissions":{"allow":["Bash"]}}`,
		`{"hooks":{},"permissions":{}}`,
		`not-json`,
	} {
		if err := ValidateClaudeSettingsJSON(raw); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	relative, err := ClaudeSettingsJSON("relative/amq", ClaudeVersion{2, 1, 101}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateClaudeSettingsJSON(relative); err == nil {
		t.Fatal("accepted a relative AMQ executable")
	}
}
