package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestPruneSelectedCapturesLeavesOtherEligibleEvidence(t *testing.T) {
	rootPath := t.TempDir()
	if err := fsq.EnsureRootDirs(rootPath); err != nil {
		t.Fatal(err)
	}
	enableInstructionCaptureForCLI(t, rootPath)
	old := time.Now().UTC().Add(-8 * 24 * time.Hour)
	selected := writeInstructionCLICapture(t, rootPath, "selected-eligible-capture", "approved for deletion\n", old)
	unselected := writeInstructionCLICapture(t, rootPath, "unselected-eligible-capture", "also eligible but not approved\n", old)
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()

	selectedPath := filepath.Join(root.Base(), "agents", thread.HumanHandle, "outbox", "sent", selected.EventID+".md")
	plan, err := instruction.PlanCapturePruning(root, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	var approved []instruction.CapturePruneApproval
	for _, approval := range plan {
		if approval.Path == selectedPath {
			approved = append(approved, approval)
		}
	}
	if len(approved) != 1 {
		t.Fatalf("selected approval = %v", approved)
	}
	removed, err := instruction.PruneSelectedCaptures(root, time.Now().UTC(), approved)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || filepath.Clean(removed[0]) != filepath.Clean(selectedPath) {
		t.Fatalf("removed paths = %v, want only the previewed path %q", removed, selectedPath)
	}
	if _, err := os.Stat(selectedPath); !os.IsNotExist(err) {
		t.Fatalf("previewed evidence was not deleted: %v", err)
	}
	otherPath := filepath.Join(fsq.AgentOutboxSent(rootPath, thread.HumanHandle), unselected.EventID+".md")
	if _, err := os.Stat(otherPath); err != nil {
		t.Fatalf("eligible but non-previewed evidence was deleted: %v", err)
	}
	record, err := instruction.Lookup(root, "", unselected.EventID)
	if err != nil || record.Words != unselected.Words || !record.Verify().OwnerVerified {
		t.Fatalf("unselected record = %#v, verification = %#v, %v", record, record.Verify(), err)
	}
}
