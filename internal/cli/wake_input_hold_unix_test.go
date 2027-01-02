//go:build darwin || linux

package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func writeInputHoldPresenceForTest(t *testing.T, root, agent, kind string, until time.Time, parked bool) {
	t.Helper()
	record := map[string]any{
		"schema": 1, "handle": agent, "status": "active",
		"last_seen":  time.Now().UTC().Format(time.RFC3339Nano),
		"input_hold": kind, "input_hold_until": until.UTC().Format(time.RFC3339Nano),
		"doorbell_parked": parked, "doorbell_attempts": 2,
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(fsq.AgentBase(root, agent), "presence.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWakeCheckReportsActiveInputHold(t *testing.T) {
	root := setupPresenceSourceFixture(t)
	stubWakeCheckRuntime(t, false, "0.49.14")
	until := time.Now().Add(5 * time.Minute).UTC().Truncate(time.Second)
	writeInputHoldPresenceForTest(t, root, "notifier", "draft", until, false)

	text, err := captureEnvStdout(t, func() error {
		return runWakeCheck([]string{"--root", root, "--me", "notifier"})
	})
	if err != nil {
		t.Fatal(err)
	}
	wantLine := fmt.Sprintf("input hold: draft until %s UTC (the owner may be typing)", until.Format("15:04:05"))
	if !strings.Contains(text, wantLine) {
		t.Errorf("wake check text lacks %q:\n%s", wantLine, text)
	}

	for _, schema := range []string{"1", "2"} {
		output, err := captureEnvStdout(t, func() error {
			return runWakeCheck([]string{"--root", root, "--me", "notifier", "--json", "--json-schema=" + schema})
		})
		if err != nil {
			t.Fatal(err)
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(output), &decoded); err != nil {
			t.Fatal(err)
		}
		fields := decoded
		if schema == "2" {
			fields = requireJSONObject(t, decoded, "wake")
		}
		if fields["input_hold"] != "draft" || fields["input_hold_until"] != until.Format(time.RFC3339Nano) {
			t.Errorf("wake check schema %s input hold = %#v", schema, fields)
		}
	}
}

func TestDoctorReportsActiveInputHoldNextToParkedDoorbell(t *testing.T) {
	root := setupPresenceSourceFixture(t)
	until := time.Now().Add(5 * time.Minute).UTC().Truncate(time.Second)
	writeInputHoldPresenceForTest(t, root, "notifier", "read", until, true)
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, "notifier"), "held.md"), []byte("held"), 0o600); err != nil {
		t.Fatal(err)
	}

	result := runOpsChecks(root, "test", false)
	parked, input := -1, -1
	for i, hint := range result.Hints {
		switch hint.Code {
		case "doorbell_parked":
			parked = i
		case "input_hold":
			input = i
			if !strings.Contains(hint.Message, "notifier") || !strings.Contains(hint.Message, "recent terminal input") ||
				!strings.Contains(hint.Message, until.Format("15:04:05")+" UTC") {
				t.Errorf("input hold message = %q", hint.Message)
			}
		}
	}
	if parked < 0 || input != parked+1 {
		t.Fatalf("doorbell_parked=%d input_hold=%d, want adjacent hints: %+v", parked, input, result.Hints)
	}
}

func TestDoctorInputHoldRequiresUnreadMail(t *testing.T) {
	root := setupPresenceSourceFixture(t)
	writeInputHoldPresenceForTest(t, root, "notifier", "draft", time.Now().Add(5*time.Minute), false)
	result := runOpsChecks(root, "test", false)
	for _, hint := range result.Hints {
		if hint.Code == "input_hold" {
			t.Fatalf("doctor showed an input hold with no unread mail: %+v", hint)
		}
	}
}

func TestInputHoldReadersRequireLiveWakeAndFutureRelease(t *testing.T) {
	for _, test := range []struct {
		name  string
		live  bool
		until func(time.Time) time.Time
	}{
		{name: "expired", live: true, until: func(now time.Time) time.Time { return now.Add(-time.Minute) }},
		{name: "no live wake", live: false, until: func(now time.Time) time.Time { return now.Add(5 * time.Minute) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			var root, agent string
			if test.live {
				root = setupPresenceSourceFixture(t)
				agent = "notifier"
			} else {
				root = secureTempDirForTest(t)
				agent = "worker"
				if err := fsq.EnsureAgentDirs(root, agent); err != nil {
					t.Fatal(err)
				}
			}
			writeInputHoldPresenceForTest(t, root, agent, "draft", test.until(time.Now()), false)
			output, err := captureEnvStdout(t, func() error {
				return runWakeCheck([]string{"--root", root, "--me", agent, "--json"})
			})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(output, `"input_hold"`) {
				t.Errorf("wake check showed an inactive input hold: %s", output)
			}
			result := runOpsChecks(root, "test", false)
			for _, hint := range result.Hints {
				if hint.Code == "input_hold" {
					t.Errorf("doctor showed an inactive input hold: %+v", hint)
				}
			}
		})
	}
}
