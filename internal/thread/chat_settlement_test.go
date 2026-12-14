package thread

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestValidChatSettlement(t *testing.T) {
	now := time.Now().UTC()
	opener := &Entry{ID: "question", From: "alpha", To: []string{HumanHandle}, Kind: format.KindQuestion,
		RawTime: now, Occurrences: []Occurrence{{Agent: "alpha", Dir: fsq.MailboxOutboxSent}}}
	chat := &Entry{ID: "chat", From: HumanHandle, To: []string{"alpha"}, Kind: format.KindStatus,
		RawTime: now.Add(time.Second), Occurrences: []Occurrence{{Agent: HumanHandle, Dir: fsq.MailboxOutboxSent}}}
	if !ValidChatSettlement(opener, chat) {
		t.Fatal("newer owner outbox message did not settle the request")
	}
}

// #2448 review: the owner outbox is the canonical chat-settlement evidence.
func TestReadOwnerChatMessage(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, HumanHandle); err != nil {
		t.Fatal(err)
	}
	raw, err := (format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "chat", From: HumanHandle,
		To: []string{"alpha"}, Thread: "chat", Kind: format.KindStatus, Created: time.Now().UTC().Format(time.RFC3339Nano)}}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root, HumanHandle), "chat.md"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	entry, err := ReadOwnerChatMessage([]ScanRoot{{Root: root}}, "chat")
	if err != nil {
		t.Fatal(err)
	}
	if entry.ID != "chat" || len(entry.Occurrences) != 1 || entry.Occurrences[0].Dir != fsq.MailboxOutboxSent {
		t.Fatalf("owner entry = %+v", entry)
	}
}

func TestChatSettlementID(t *testing.T) {
	marker := &Entry{From: HumanHandle, Kind: format.KindDecision, Labels: []string{SettledThrough},
		Context:     map[string]any{SettledForContextKey: "alpha", SettledInChat: "chat"},
		Occurrences: []Occurrence{{Agent: HumanHandle, Dir: fsq.MailboxOutboxSent}}}
	if id, ok := ChatSettlementID(marker); !ok || id != "chat" {
		t.Fatalf("ChatSettlementID() = %q, %t", id, ok)
	}
}
