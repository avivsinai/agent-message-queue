package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestCleanupWithoutCaptureCandidatesDoesNotRecoverOwnerEvidence(t *testing.T) {
	rootPath := newCleanupMailboxRoot(t, thread.HumanHandle)
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	cfg := instruction.CaptureConfig{Schema: instruction.CaptureSchema, Seat: thread.HumanHandle,
		RootNamespace: rootPath, Harness: "claude", MaxRecords: 1, MaxAgeSeconds: 60}
	if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	ordinary := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "ordinary-history",
		From: thread.HumanHandle, To: []string{"lead"}, Thread: "p2p/lead__user",
		Created: time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339Nano)}, Body: "ordinary history\n"}
	data, err := ordinary.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxCur(rootPath, thread.HumanHandle), "ordinary-history.md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	directory := fsq.AgentOutboxSent(rootPath, thread.HumanHandle)
	staged := filepath.Join(directory, ".amq-prune-orphan.md.staged")
	original := filepath.Join(directory, "orphan.md")
	if err := os.WriteFile(staged, []byte("staged owner words"), 0o600); err != nil {
		t.Fatal(err)
	}
	clearRoutingEnv()
	t.Setenv(envMe, "restore-after-test")
	_ = os.Unsetenv(envMe)
	var runErr error
	_, _ = captureOutput(t, func() error {
		runErr = runCleanup([]string{"--root", rootPath, "--history-older-than", "1ns", "--yes"})
		return nil
	})
	if runErr != nil {
		t.Fatalf("history cleanup with no capture candidates: %v", runErr)
	}
	if got, err := os.ReadFile(staged); err != nil || string(got) != "staged owner words" {
		t.Fatalf("empty capture cleanup changed staging: %q, %v", got, err)
	}
	if _, err := os.Stat(original); !os.IsNotExist(err) {
		t.Fatalf("empty capture cleanup restored an owner file: %v", err)
	}
}
