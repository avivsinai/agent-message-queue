package board

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

func TestInjectedWakeLineDoesNotBecomeFloorOwnerMessage(t *testing.T) {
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
	defer func() { _ = root.Close() }()
	cfg := instruction.CaptureConfig{Schema: instruction.CaptureSchema, Seat: "lead", RootNamespace: root.Base(), Enabled: true,
		Harness: "claude", NativeSession: "session-1", TargetID: "terminal-1", Instance: "instance-1",
		MaxRecords: instruction.DefaultMaxRecords, MaxAgeSeconds: int64(instruction.DefaultMaxAge / time.Second)}
	if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, time.January, 3, 12, 0, 0, 0, time.UTC)
	input := instruction.TerminalInput{Harness: "claude", NativeSession: "session-1", Seat: "lead", TargetID: "terminal-1", Instance: "instance-1",
		EventID: "2026-01-03T11-59-00.000Z_pid123_injected", Interactive: true, ObservedAt: at, Words: harness.Doorbell, SourceBodySHA256: instruction.Digest(harness.Doorbell)}
	result, err := instruction.CaptureTerminal(root, input)
	if err != nil || result.Captured || result.Reason != "amq_wake_notice" {
		t.Fatalf("injected capture = %+v, %v", result, err)
	}
	records, err := instruction.ProjectAll(root)
	if err != nil || len(records) != 0 {
		t.Fatalf("injected text produced records: %+v, %v", records, err)
	}
	if got := instructionOverdueForTest(t, Model{Generation: 1, PublishedAt: at, GeneratedAt: at, InstructionsRead: true}, at.Add(15*time.Minute)); len(got) != 0 {
		t.Fatalf("injected text produced a floor problem: %+v", got)
	}
}
