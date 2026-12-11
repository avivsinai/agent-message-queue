package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

func configurePiCaptureForBindingTest(t *testing.T, root string) {
	t.Helper()
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	if err := runInstructionConfigure([]string{"--root", root, "--seat", "lead", "--harness", "pi",
		"--native-session", "sess-abc", "--target-id", "pi:lead", "--instance", "inst-abc", "--enable", "--json"}); err != nil {
		t.Fatal(err)
	}
}

func TestInstructionCaptureComparesPiSessionPin(t *testing.T) {
	for _, test := range []struct {
		name  string
		pin   string
		match bool
	}{
		{name: "matching pin", pin: "sess-abc", match: true},
		{name: "different pin", pin: "sess-other"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			if err := fsq.EnsureRootDirs(root); err != nil {
				t.Fatal(err)
			}
			configurePiCaptureForBindingTest(t, root)
			t.Setenv(envMe, "lead")
			t.Setenv(sessionguard.PiSessionEnv, test.pin)
			input := instruction.TerminalInput{Harness: "pi", Seat: "lead", NativeSession: "sess-abc",
				TargetID: "pi:lead", Instance: "inst-abc", EventID: "2026-01-02T03-04-05.006Z_pid123_abcd1234",
				Interactive: true, ObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC), Words: "owner words"}
			wire, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			var runErr error
			stdout, _ := captureOutput(t, func() error {
				runErr = runNativeInstructionCapture([]string{"--root", root}, bytes.NewReader(wire))
				return nil
			})
			if test.match {
				var result instruction.CaptureResult
				if err := json.Unmarshal([]byte(stdout), &result); err != nil || runErr != nil || !result.Captured {
					t.Fatalf("matching Pi session capture = %#v, %v (%s)", result, runErr, stdout)
				}
				return
			}
			if runErr == nil {
				t.Fatal("mismatched AMQ_PI_SESSION_ID was accepted")
			}
			if _, err := os.Stat(filepath.Join(root, "agents", "user", "outbox", "sent", input.EventID+".md")); !os.IsNotExist(err) {
				t.Fatalf("mismatched Pi session wrote evidence: %v", err)
			}
		})
	}
}

func TestInstructionConfigureUnknownSeatCreatesNothing(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"version":1,"agents":["lead"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	err := runInstructionConfigure([]string{"--root", root, "--seat", "stranger", "--harness", "pi",
		"--native-session", "sess-abc", "--target-id", "pi:stranger", "--instance", "inst-abc", "--enable", "--json"})
	if err == nil {
		t.Fatal("unknown capture seat was accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "agents", "stranger")); !os.IsNotExist(err) {
		t.Fatalf("unknown seat created a mailbox directory: %v", err)
	}
}
