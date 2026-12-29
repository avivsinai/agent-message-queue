package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func openDoctorInstructionRoot(t *testing.T) (string, *fsq.DeliveryRoot) {
	t.Helper()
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
	return path, root
}

// Regression for bead agent-message-queue-6k55: doctor must describe the
// ordinary owner-message path that takes in a staged capture.
func TestDoctorStagedCaptureIsTakenInByNextOwnerMessage(t *testing.T) {
	path, root := openDoctorInstructionRoot(t)
	cfg := instruction.CaptureConfig{
		Schema: instruction.CaptureSchema, Seat: "lead", RootNamespace: path,
		Enabled: true, Harness: "claude", NativeSession: "session-1",
		TargetID: "cc-lead", Instance: "instance-1", MaxRecords: 256, MaxAgeSeconds: 60,
	}
	if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	input := instruction.TerminalInput{
		Harness: "claude", Seat: "lead", NativeSession: "session-1",
		TargetID: "cc-lead", Instance: "instance-1",
		EventID: "2026-01-02T03-04-05.006Z_pid123_abcd1234", Interactive: true,
		Words: "staged owner words", ObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC),
	}
	captured, err := instruction.CaptureTerminal(root, input)
	if err != nil || !captured.Captured || captured.Reason != "" {
		t.Fatalf("initial capture = %#v, %v", captured, err)
	}
	directory := fsq.AgentOutboxSent(path, thread.HumanHandle)
	staged := filepath.Join(directory, ".amq-capture-stale.md")
	if err := os.Rename(filepath.Join(directory, input.EventID+".md"), staged); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Second)
	if err := os.Chtimes(staged, old, old); err != nil {
		t.Fatal(err)
	}
	check := checkInstructionStagedCaptures(path)
	if check.Status != "warn" || !strings.Contains(check.Message, "1 staged owner message") ||
		!strings.Contains(check.Message, "next owner message") ||
		!strings.Contains(check.Message, "original recording binding may no longer match") ||
		!strings.Contains(check.Message, "unreadable") || !strings.Contains(check.Message, "kept") {
		t.Fatalf("stale staging check = %#v", check)
	}

	next := input
	next.EventID = "2026-01-02T03-04-06.006Z_pid123_abcd5678"
	next.Words = "next owner words"
	next.ObservedAt = next.ObservedAt.Add(time.Second)
	captured, err = instruction.CaptureTerminal(root, next)
	if err != nil || !captured.Captured || captured.Reason != "" {
		t.Fatalf("next capture = %#v, %v", captured, err)
	}
	if check = checkInstructionStagedCaptures(path); check.Status != "ok" {
		t.Fatalf("staging check after next owner message = %#v", check)
	}
	record, err := instruction.Lookup(root, "", input.EventID)
	if err != nil || record.Words != input.Words || !record.Verify().OwnerVerified {
		t.Fatalf("ingested owner message = %#v, %v", record, err)
	}
}

// Regression for bead agent-message-queue-6k55: neither warning may name a
// cleanup command that cannot repair both reported states.
func TestDoctorOwnerMessageWarningsDoNotNameCleanup(t *testing.T) {
	path, root := openDoctorInstructionRoot(t)
	if err := root.EnsureAgentDir(thread.HumanHandle, fsq.MailboxOutboxSent); err != nil {
		t.Fatal(err)
	}
	directory := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	stagedName := ".amq-capture-stale.md"
	if _, err := root.WriteFileAtomic(directory, stagedName, []byte("staged"), 0o600); err != nil {
		t.Fatal(err)
	}
	conflictName := ".amq-prune-evidence.md.conflict-0123456789abcdef"
	if _, err := root.WriteFileAtomic(directory, conflictName, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Second)
	if err := os.Chtimes(filepath.Join(path, directory, stagedName), old, old); err != nil {
		t.Fatal(err)
	}

	staged := checkInstructionStagedCaptures(path)
	conflict := checkInstructionPruneConflicts(path)
	for _, check := range []doctorCheck{staged, conflict} {
		if check.Status != "warn" || strings.Contains(check.Message, "amq cleanup") {
			t.Fatalf("owner-message check = %#v", check)
		}
	}
	if !strings.Contains(conflict.Message, "retained owner-message conflict") ||
		!strings.Contains(conflict.Message, "docs/owner-instructions.md#observe-an-owner-terminal") {
		t.Fatalf("conflict check = %#v", conflict)
	}

	fresh := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(path, directory, stagedName), fresh, fresh); err != nil {
		t.Fatal(err)
	}
	if check := checkInstructionStagedCaptures(path); check.Status != "ok" {
		t.Fatalf("fresh staging check = %#v", check)
	}
	if err := os.Remove(filepath.Join(path, directory, conflictName)); err != nil {
		t.Fatal(err)
	}
	if check := checkInstructionPruneConflicts(path); check.Status != "ok" || !strings.Contains(check.Message, "no retained") {
		t.Fatalf("cleared conflict check = %#v", check)
	}
}
