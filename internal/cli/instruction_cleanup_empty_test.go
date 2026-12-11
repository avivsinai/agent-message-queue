package cli

import (
	"os"
	"path/filepath"
	"testing"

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
		RootNamespace: rootPath, Harness: "pi", MaxRecords: 1, MaxAgeSeconds: 60}
	if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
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
	_, _ = captureOutput(t, func() error {
		return runCleanup([]string{"--root", rootPath, "--history-older-than", "1ns", "--yes"})
	})
	if got, err := os.ReadFile(staged); err != nil || string(got) != "staged owner words" {
		t.Fatalf("empty capture cleanup changed staging: %q, %v", got, err)
	}
	if _, err := os.Stat(original); !os.IsNotExist(err) {
		t.Fatalf("empty capture cleanup restored an owner file: %v", err)
	}
}
