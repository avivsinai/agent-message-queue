package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

func TestNativeInstructionReceiverGuardRails(t *testing.T) {
	// OI-F4: a removed stub or harness-identity guard must fail this live-record test.
	t.Setenv("AM_ME", "")
	clearInstructionAgentMarkers(t)
	path := t.TempDir()
	if err := fsq.EnsureRootDirs(path); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := instruction.WriteCaptureConfig(root, instruction.CaptureConfig{
		Schema: instruction.CaptureSchema, Enabled: true, Seat: "lead", RootNamespace: path,
		Harness: "pi", NativeSession: "session-1", TargetID: "pi:lead", Instance: "instance-1",
		MaxRecords: instruction.DefaultMaxRecords, MaxAgeSeconds: int64(instruction.DefaultMaxAge / time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		me     string
		stubID string
		reason string
	}{
		{name: "granted stub", me: "lead", stubID: "granted-1", reason: "amq_granted_stub"},
		{name: "harness identity mismatch", me: "coder"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := instruction.TerminalInput{Harness: "pi", NativeSession: "session-1", Seat: "lead",
				TargetID: "pi:lead", Instance: "instance-1", EventID: "native-guard-event",
				Interactive: true, Words: "todo: must not be attributed to the owner", ObservedAt: time.Now().UTC()}
			wire := struct {
				instruction.TerminalInput
				StubID string `json:"stub_id,omitempty"`
			}{TerminalInput: input, StubID: tc.stubID}
			data, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"--root", path, "--me", tc.me}
			if tc.reason != "" {
				stdout, _ := captureOutput(t, func() error {
					return runNativeInstructionCapture(args, bytes.NewReader(data))
				})
				var result instruction.CaptureResult
				if err := json.Unmarshal([]byte(stdout), &result); err != nil || result.Captured || result.Reason != tc.reason {
					t.Fatalf("result = %#v, error = %v", result, err)
				}
			} else {
				var callErr error
				_, _ = captureOutput(t, func() error {
					callErr = runNativeInstructionCapture(args, bytes.NewReader(data))
					return nil
				})
				if callErr == nil || GetExitCode(callErr) != ExitContextMismatch {
					t.Fatalf("identity mismatch error = %v", callErr)
				}
			}
			if _, err := instruction.Lookup(root, root.Base(), input.EventID); !errors.Is(err, instruction.ErrNotFound) {
				t.Fatalf("guard wrote owner evidence: %v", err)
			}
		})
	}
}
