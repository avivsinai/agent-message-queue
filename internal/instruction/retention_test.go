package instruction

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestCaptureHistoryDoesNotProtectAgentShapedMessages(t *testing.T) {
	// OI-F7: agent messages keep ordinary history bounds even on the evidence thread.
	root, _, _, _ := captureFixture(t)
	agent := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: "agent-ledger-shaped", From: "lead", To: []string{thread.HumanHandle},
		Thread: CaptureThread, Kind: format.KindEvent, Created: time.Now().UTC().Format(time.RFC3339Nano),
		Context: map[string]any{CaptureContext: "agent-controlled metadata"},
	}, Body: "not owner evidence\n"}
	owner := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: "owner-marked-evidence", From: thread.HumanHandle, To: []string{thread.HumanHandle},
		Thread: CaptureThread, Kind: format.KindEvent, Created: time.Now().UTC().Format(time.RFC3339Nano),
		Context: map[string]any{CaptureContext: "unknown metadata retained conservatively"},
	}, Body: "unknown owner-marked history\n"}
	for _, msg := range []format.Message{agent, owner} {
		data, err := msg.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		dir := fsq.MailboxRootRelativePath(msg.Header.From, fsq.MailboxOutboxSent)
		if msg.Header.From != thread.HumanHandle {
			// Exercise the real owner inbox/history scope, not a second
			// outbox that never claims the reserved sender's history.
			if err := fsq.EnsureAgentDirs(root.Base(), thread.HumanHandle); err != nil {
				t.Fatal(err)
			}
			dir = fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxCur)
		}
		if _, err := root.WriteFileAtomic(dir, msg.Header.ID+".md", data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keep, _, err := CaptureHistoryIDs(root)
	if err != nil {
		t.Fatal(err)
	}
	if keep[agent.Header.ID] {
		t.Fatal("agent-controlled metadata can prevent ordinary history retention")
	}
	if !keep[owner.Header.ID] {
		t.Fatal("owner-marked unknown evidence became disposable")
	}
}
