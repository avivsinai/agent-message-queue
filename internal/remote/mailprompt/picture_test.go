package mailprompt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestPublishPictureReplayPrecedesRecipientPolicy(t *testing.T) {
	for _, box := range []string{"new", "cur"} {
		t.Run(box, func(t *testing.T) {
			root := pinnedTestRoot(t)
			if err := fsq.EnsureAgentDirs(root.Base(), "carrier"); err != nil {
				t.Fatal(err)
			}
			const id = "already-delivered"
			message := format.Message{Header: format.Header{
				Schema: format.CurrentSchema, ID: id, From: "carrier", To: []string{"agent"},
				Created: time.Now().UTC().Format(time.RFC3339Nano),
			}, Body: "[image: agents/carrier/remote-files/id.png]"}
			data, err := message.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fsq.DeliverToInbox(root, "agent", id+".md", data); err != nil {
				t.Fatal(err)
			}
			if box == "cur" {
				if err := os.Rename(filepath.Join(fsq.AgentInboxNew(root.Base(), "agent"), id+".md"), filepath.Join(fsq.AgentInboxCur(root.Base(), "agent"), id+".md")); err != nil {
					t.Fatal(err)
				}
			}
			err = Publish(root, id, time.Now(), Prompt{To: "agent", From: "carrier", Body: message.Body})
			if err != nil {
				t.Fatalf("delivered prompt was refused by current policy: %v", err)
			}
		})
	}
}

func TestPublishPictureMetadataRefusesAgentBeforeWrites(t *testing.T) {
	root := pinnedTestRoot(t)
	dir := root.Base()
	prompt := Prompt{To: "agent", From: "carrier", Body: "ordinary text", Context: map[string]any{
		"pictures": []any{map[string]any{"ref": "agents/carrier/remote-files/id.png"}},
	}}
	err := Publish(root, "picture-question", time.Now(), prompt)
	if err == nil || !strings.Contains(err.Error(), "code=reserved_context") {
		t.Fatalf("Publish error = %v", err)
	}
	if _, definite := NotDeliveredReason(err); !definite {
		t.Fatalf("policy refusal is not a definite non-delivery: %v", err)
	}
	if _, statErr := os.Stat(fsq.AgentBase(dir, "carrier")); !os.IsNotExist(statErr) {
		t.Fatalf("refused prompt created the carrier mailbox: %v", statErr)
	}
	entries, readErr := os.ReadDir(fsq.AgentInboxNew(dir, "agent"))
	if readErr != nil || len(entries) != 0 {
		t.Fatalf("destination inbox = %v, err=%v", entries, readErr)
	}
}
