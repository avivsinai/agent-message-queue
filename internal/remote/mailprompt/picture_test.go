package mailprompt

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestPublishPictureMetadataCannotBypassRecipientPolicy(t *testing.T) {
	dir := canonicalTempDir(t)
	if err := fsq.EnsureAgentDirs(dir, "destination"); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(dir, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	record := agentidentity.New("destination", "pi", "", time.Now())
	record.Launch = &agentidentity.LaunchFacts{Model: "unsupported-model"}
	if err := agentidentity.Publish(root, record); err != nil {
		t.Fatal(err)
	}
	prompt := Prompt{To: "destination", From: "carrier", Body: "ordinary text", Context: map[string]any{
		"pictures": []any{map[string]any{"ref": "agents/carrier/remote-files/id.png"}},
	}}
	err = Publish(root, "picture-question", time.Now(), prompt)
	if err == nil || !strings.Contains(err.Error(), "code=recipient_unknown") {
		t.Fatalf("Publish error = %v", err)
	}
	if _, definite := NotDeliveredReason(err); !definite {
		t.Fatalf("policy refusal is not a definite non-delivery: %v", err)
	}
	if _, statErr := os.Stat(fsq.AgentBase(dir, "carrier")); !os.IsNotExist(statErr) {
		t.Fatalf("refused prompt created the carrier mailbox: %v", statErr)
	}
	entries, readErr := os.ReadDir(fsq.AgentInboxNew(dir, "destination"))
	if readErr != nil || len(entries) != 0 {
		t.Fatalf("destination inbox = %v, err=%v", entries, readErr)
	}
}
