package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTeamDefaultsCommandRoundTrip(t *testing.T) {
	clearTeamOwnerEnvironment(t)
	t.Setenv("HOME", t.TempDir())
	var stdout bytes.Buffer
	if err := runTeamDefaults([]string{"--lead", "claude:claude-opus-5-5", "--coders", "2:pi:openai/gpt-5.5:high", "--launcher", "ghostty"}, &stdout); err != nil {
		t.Fatal(err)
	}
	path, err := teamDefaultsPath()
	if err != nil {
		t.Fatal(err)
	}
	defaults, found, err := readTeamDefaults(path)
	if err != nil || !found {
		t.Fatalf("read defaults: found=%t err=%v", found, err)
	}
	if defaults.Launcher != "ghostty" || len(defaults.Seats) != 3 || defaults.Seats[0].Harness != "claude" || defaults.Seats[1].Model != "openai/gpt-5.5:high" {
		t.Fatalf("defaults = %+v", defaults)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("defaults mode = %v, err=%v", info.Mode(), err)
	}
	stdout.Reset()
	if err := runTeamDefaults([]string{"--reset"}, &stdout); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) || !strings.Contains(stdout.String(), "Team defaults removed") {
		t.Fatalf("reset path error=%v output=%q", err, stdout.String())
	}
}

func TestTeamDefaultsWritePreservesUnknownKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "team-defaults.json")
	original := []byte(`{"future":{"keep":true},"seats":[{"type":"lead","harness":"claude","model":"claude-opus-5-5"},{"type":"coder","harness":"codex","model":"gpt-5.5"},{"type":"coder","harness":"pi","model":"openai/gpt-5.5:high"},{"type":"coder","harness":"agy","model":"gemini-3-pro"}],"launcher":"ghostty"}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	defaults, found, err := readTeamDefaults(path)
	if err != nil || !found || len(defaults.Seats) != 4 {
		t.Fatalf("defaults = %+v, found=%t, err=%v", defaults, found, err)
	}
	defaults.Launcher = "tmux"
	if err := writeTeamDefaults(path, defaults); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil || string(document["future"]) != `{"keep":true}` {
		t.Fatalf("unknown key was not preserved: %s, %v", raw, err)
	}
}

func TestTeamDefaultsRefusesUnsafeOrInvalidFiles(t *testing.T) {
	t.Run("unknown seat field", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "team-defaults.json")
		raw := []byte(`{"seats":[{"type":"lead","harness":"claude","model":"claude-opus-5-5","role":"lead"}],"launcher":"tmux"}`)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := readTeamDefaults(path); err == nil || !strings.Contains(err.Error(), "seats[0]") || !strings.Contains(err.Error(), "amq team defaults") {
			t.Fatalf("unknown seat field error = %v", err)
		}
	})
}
