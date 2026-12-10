package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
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
		pin    string
		stubID string
		reason string
	}{
		{name: "granted stub", me: "lead", stubID: "granted-1", reason: "amq_granted_stub"},
		{name: "harness identity mismatch", me: "coder"},
		{name: "AM_ME cannot be widened by --me", me: "lead", pin: "coder"},
		{name: "malformed AM_ME", me: "lead", pin: "coder/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AM_ME", tc.pin)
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

func TestOwnerProofWritersEnforceAMME(t *testing.T) {
	// Keep this table exhaustive for CLI paths that write or delete owner proof.
	t.Setenv("AM_ME", "coder")
	clearInstructionAgentMarkers(t)
	var root string
	var evidence instructionCLIInput
	input := instruction.TerminalInput{Harness: "pi", NativeSession: "session-1", Seat: "lead",
		TargetID: "pi:lead", Instance: "instance-1", EventID: "owner-proof-native-pin",
		Interactive: true, Words: "must not cross the pinned identity", ObservedAt: time.Now().UTC()}
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{name: "instruction capture", run: func() error {
			return runNativeInstructionCapture([]string{"--root", root, "--me", "lead"}, bytes.NewReader(data))
		}},
		{name: "lifecycle promote", run: func() error {
			return runInstruction([]string{"promote", "--root", root, "--me", "lead", "--json", evidence.EventID})
		}},
		{name: "lifecycle resolve", run: func() error {
			return runInstruction([]string{"resolve", "--root", root, "--me", "lead", "--state", "done", "--expected", "missing", "--json", evidence.EventID})
		}},
		{name: "lifecycle supersede", run: func() error {
			return runInstruction([]string{"supersede", "--root", root, "--me", "user", "--expected", "missing", "--body-sha256", instruction.Digest("x"), "--successor", "other", "--json", evidence.EventID})
		}},
		{name: "destructive capture cleanup", run: func() error {
			return runCleanup([]string{"--root", root, "--me", "lead", "--history-max-size", "1B", "--yes", "--json"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root = t.TempDir()
			if err := fsq.EnsureRootDirs(root); err != nil {
				t.Fatal(err)
			}
			enableInstructionCaptureForCLI(t, root)
			evidence = writeInstructionCLICapture(t, root, "owner-proof-cleanup-pin", "preserve owner evidence\n", time.Now().UTC().Add(-8*24*time.Hour))
			var callErr error
			_, _ = captureOutput(t, func() error {
				callErr = tc.run()
				return nil
			})
			if callErr == nil || GetExitCode(callErr) != ExitContextMismatch {
				t.Fatalf("AM_ME bypass error = %v, want context mismatch", callErr)
			}
			if _, err := os.Stat(filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), evidence.EventID+".md")); err != nil {
				t.Fatalf("refused %s changed owner evidence: %v", tc.name, err)
			}
		})
	}
}

func TestLifecycleRejectsMalformedAMME(t *testing.T) {
	t.Setenv("AM_ME", "coder/")
	clearInstructionAgentMarkers(t)
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	evidence := writeInstructionCLICapture(t, root, "owner-proof-malformed-pin", "preserve owner evidence\n", time.Now().UTC())
	err := runInstruction([]string{"promote", "--root", root, "--json", evidence.EventID})
	if err == nil || GetExitCode(err) != ExitContextMismatch {
		t.Fatalf("malformed AM_ME error = %v, want context mismatch", err)
	}
	if _, err := os.Stat(filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), evidence.EventID+".md")); err != nil {
		t.Fatalf("malformed AM_ME changed owner evidence: %v", err)
	}
}
