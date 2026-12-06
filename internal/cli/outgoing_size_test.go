package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Outside review 2026-12-06 finding 3: readers reject a serialized message
// over MaxMessageSize, so send/reply must reject before their first publication.
func TestSendAndReplyRefuseOversizedSerializedMessageBeforePublication(t *testing.T) {
	root := initializedSendMailboxRoot(t, "alice", "bob")
	bodyFile := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(bodyFile, []byte(strings.Repeat("x", format.MaxMessageSize+1)), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	originalID, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	original := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: originalID, From: "bob", To: []string{"alice"},
		Thread: "p2p/alice__bob", Subject: "original", Created: now.UTC().Format(time.RFC3339Nano),
	}, Body: "short request"}
	data, err := original.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deliverToInboxesForTest(t, root, []string{"alice"}, originalID+".md", data); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name  string
		reply bool
		args  []string
	}{
		{name: "send oversized body file", args: []string{"--to", "bob", "--body", "@" + bodyFile}},
		{name: "send exact body limit with overhead", args: []string{"--to", "bob", "--body", strings.Repeat("x", format.MaxMessageSize)}},
		{name: "reply oversized body file", reply: true, args: []string{"--id", originalID, "--body", "@" + bodyFile}},
		{name: "reply exact body limit with overhead", reply: true, args: []string{"--id", originalID, "--body", strings.Repeat("x", format.MaxMessageSize)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			args := append([]string{"--root", root, "--me", "alice"}, test.args...)
			_, _, err := captureEnvOutput(t, func() error {
				if test.reply {
					return runReply(args)
				}
				return runSend(args)
			})
			if GetExitCode(err) != ExitUsage || !errors.Is(err, format.ErrMessageTooLarge) {
				t.Fatalf("error=%v exit=%d, want maximum-size usage refusal", err, GetExitCode(err))
			}
			for _, dir := range []string{
				fsq.AgentInboxNew(root, "bob"), fsq.AgentInboxCur(root, "bob"),
				fsq.AgentInboxTmp(root, "bob"), filepath.Join(root, "agents", "bob", "dlq", "new"),
				fsq.AgentOutboxSent(root, "alice"),
			} {
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				if len(entries) != 0 {
					t.Fatalf("%s published %v", dir, entries)
				}
			}
		})
	}
}
