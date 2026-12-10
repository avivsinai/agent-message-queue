package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestHostSendAndReplyQueueBridgeMessage(t *testing.T) {
	root := initializedSendMailboxRoot(t, "alice")
	if err := os.MkdirAll(filepath.Join(root, "bridge"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bridge", "host-id"), []byte("box\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var destinations []string
	var payloads []format.Message
	oldExec := execBridgePut
	oldLook := lookAmqBridge
	execBridgePut = func(binary, sourceRoot, destination string, data []byte) error {
		if binary != "amq-bridge-test" || sourceRoot != root {
			t.Fatalf("bridge command = %q root = %q", binary, sourceRoot)
		}
		message, err := format.ParseMessage(data)
		if err != nil {
			t.Fatal(err)
		}
		destinations = append(destinations, destination)
		payloads = append(payloads, message)
		return nil
	}
	lookAmqBridge = func() (string, error) { return "amq-bridge-test", nil }
	t.Cleanup(func() { execBridgePut, lookAmqBridge = oldExec, oldLook })

	if _, _, err := captureEnvOutput(t, func() error {
		return runSend([]string{"--root", root, "--me", "alice", "--to", "mac/claude", "--subject", "bridge request", "--body", "hello mac"})
	}); err != nil {
		t.Fatalf("host send: %v", err)
	}
	if len(payloads) != 1 || payloads[0].Header.From != "alice" || strings.Join(payloads[0].Header.To, ",") != "mac/claude" ||
		payloads[0].Header.Thread != "p2p/box/alice__mac/claude" {
		t.Fatalf("host send payload: %#v", payloads)
	}
	if destinations[0] != "mac/claude" {
		t.Fatalf("destination = %q", destinations[0])
	}
	if entries, err := os.ReadDir(fsq.AgentOutboxSent(root, "alice")); err != nil || len(entries) != 1 {
		t.Fatalf("host send outbox entries = %v, err = %v", entries, err)
	}

	incoming := payloads[0]
	incoming.Header.ID = "remote-request"
	incoming.Header.From = "mac/claude"
	incoming.Header.To = []string{"alice"}
	incoming.Header.Kind = format.KindQuestion
	incoming.Header.ReplyTo = "claude@foreign"
	incoming.Header.ReplyProject = "foreign"
	incoming.Header.FromProject = "foreign"
	data, err := incoming.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	const storedID = "xfer-remote-request.md"
	if _, err := deliverToInboxesForTest(t, root, []string{"alice"}, storedID, data); err != nil {
		t.Fatal(err)
	}
	if _, _, err := captureEnvOutput(t, func() error {
		return runReply([]string{"--root", root, "--me", "alice", "--id", storedID, "--body", "answer"})
	}); err != nil {
		t.Fatalf("host reply: %v", err)
	}
	if len(payloads) != 2 || destinations[1] != "mac/claude" || payloads[1].Header.From != "alice" ||
		payloads[1].Header.Thread != incoming.Header.Thread || len(payloads[1].Header.Refs) != 1 || payloads[1].Header.Refs[0] != "remote-request" {
		t.Fatalf("host reply payload: %#v", payloads)
	}
	if entries, err := os.ReadDir(fsq.AgentOutboxSent(root, "alice")); err != nil || len(entries) != 2 {
		t.Fatalf("host reply outbox entries = %v, err = %v", entries, err)
	}
	if err := runReply([]string{"--root", root, "--me", "alice", "--id", storedID, "--body", "remote verdict", "--verdict", "go"}); GetExitCode(err) != ExitUsage {
		t.Fatalf("host verdict error = %v, want usage refusal", err)
	}
	if len(payloads) != 2 {
		t.Fatalf("refused host verdict queued a transfer: %d payloads", len(payloads))
	}
}

func TestHostSendRejectsLocalOnlyOptions(t *testing.T) {
	root := initializedSendMailboxRoot(t, "alice")
	if err := os.MkdirAll(filepath.Join(root, "bridge"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bridge", "host-id"), []byte("box\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, option := range [][]string{
		{"--to", "mac/claude,alice"},
		{"--project", "peer"},
		{"--session", "other"},
		{"--wait-for", "drained"},
		{"--follow-up", "1m"},
		{"--news-within", "1m"},
	} {
		args := []string{"--root", root, "--me", "alice", "--body", "hello"}
		if len(option) > 1 && option[0] == "--to" {
			args = append(args, option...)
		} else {
			args = append(args, "--to", "mac/claude")
			args = append(args, option...)
		}
		if err := runSend(args); GetExitCode(err) != ExitUsage {
			t.Errorf("options %v: error = %v, want usage refusal", option, err)
		}
	}
	if entries, err := os.ReadDir(fsq.AgentInboxNew(root, "alice")); err != nil || len(entries) != 0 {
		t.Fatalf("refused sends wrote local inbox: entries=%v err=%v", entries, err)
	}
}
