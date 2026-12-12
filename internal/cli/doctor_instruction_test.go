package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestDoctorReportsStaleStagedCaptures(t *testing.T) {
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
	if err := root.EnsureAgentDir(thread.HumanHandle, fsq.MailboxOutboxSent); err != nil {
		t.Fatal(err)
	}
	directory := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	name := ".amq-capture-stale.md"
	if _, err := root.WriteFileAtomic(directory, name, []byte("staged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	absolute := filepath.Join(path, directory, name)
	old := time.Now().Add(-time.Second)
	if err := os.Chtimes(absolute, old, old); err != nil {
		t.Fatal(err)
	}
	check := checkInstructionStagedCaptures(path)
	if check.Status != "warn" || !strings.Contains(check.Message, "1 staged capture") {
		t.Fatalf("stale staging check = %#v", check)
	}
	now := time.Now()
	if err := os.Chtimes(absolute, now, now); err != nil {
		t.Fatal(err)
	}
	check = checkInstructionStagedCaptures(path)
	if check.Status != "ok" {
		t.Fatalf("fresh staging check = %#v", check)
	}
}

func TestDoctorReportsRetainedPruneConflictCount(t *testing.T) {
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
	if err := root.EnsureAgentDir(thread.HumanHandle, fsq.MailboxOutboxSent); err != nil {
		t.Fatal(err)
	}
	directory := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	name := ".amq-prune-evidence.md.conflict-0123456789abcdef"
	if _, err := root.WriteFileAtomic(directory, name, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	check := checkInstructionPruneConflicts(path)
	if check.Status != "warn" || !strings.Contains(check.Message, "1 retained prune conflict") {
		t.Fatalf("conflict check = %#v", check)
	}
	if err := os.Remove(filepath.Join(path, directory, name)); err != nil {
		t.Fatal(err)
	}
	check = checkInstructionPruneConflicts(path)
	if check.Status != "ok" || !strings.Contains(check.Message, "no retained") {
		t.Fatalf("cleared conflict check = %#v", check)
	}
}
