package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// Regression: #849, a handle with no mailbox reaches the
// header-ID scan in reply (reply has no requireMailboxDeliveryRoot guard).
// A missing candidate directory is definitive absence, so the lookup must
// report not-found (exit 3), not a raw open failure (exit 1). read --id is
// covered for the same shape because it shares the scan.
func TestHeaderIDLookupWithMissingMailboxIsNotFound(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(root string) error
	}{
		{
			name: "reply",
			run: func(root string) error {
				_, _, err := captureEnvOutput(t, func() error {
					return runReply([]string{"--root", root, "--me", "nobodyhandle", "--id", "2026-09-22T10-00-00.000Z_pid12345_a1b2c3d4", "--body", "ping", "--json"})
				})
				return err
			},
		},
		{
			name: "read",
			run: func(root string) error {
				_, _, err := captureEnvOutput(t, func() error {
					return runRead([]string{"--root", root, "--me", "nobodyhandle", "--id", "2026-09-22T10-00-00.000Z_pid12345_a1b2c3d4", "--json"})
				})
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The root knows the handle (config lists it) but the agent's
			// mailbox directories were never created: the typo'd --me /
			// wrong-root trigger from the live repro.
			root := initializedSendMailboxRoot(t)
			configureSendTestRoot(t, root, "nobodyhandle")
			err := tc.run(root)
			if err == nil {
				t.Fatal("expected not-found for a handle without a mailbox")
			}
			if code := GetExitCode(err); code != ExitNotFound {
				t.Fatalf("missing mailbox must exit 3, got %d: %v", code, err)
			}
		})
	}
}

// Regression agent-message-queue-xh9k: a reply from the wrong pinned
// session or acting handle omitted the searched identity from its refusal.
func TestReplyNotFoundNamesSearchedRootAndHandle(t *testing.T) {
	const id = "2026-12-09T00-10-45.080Z_pid82077_b180f5f9"
	parent := t.TempDir()
	searchRoot := sessionRoot(t, parent, "search", "alice", "bob")
	messageRoot := sessionRoot(t, parent, "message", "alice", "bob")
	data, err := (format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: id, From: "bob", To: []string{"alice"},
		Thread: "p2p/alice__bob", Subject: "Original", Created: "2026-12-09T00:10:45Z",
		Kind: format.KindTodo,
	}, Body: "Work item."}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	filename := id + ".md"
	if _, err := deliverToInboxForTest(t, messageRoot, "alice", filename, data); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(
		filepath.Join(messageRoot, "agents", "alice", "inbox", "new", filename),
		filepath.Join(messageRoot, "agents", "alice", "inbox", "cur", filename),
	); err != nil {
		t.Fatal(err)
	}
	pinSendSessionForTest(t, filepath.Dir(searchRoot), searchRoot, "search")
	t.Setenv(envMe, "bob")
	_, _, err = captureEnvOutput(t, func() error {
		return runReply([]string{"--me", "alice", "--id", id, "--body", "Done"})
	})
	if GetExitCode(err) != ExitNotFound {
		t.Fatalf("wrong session and handle: %v", err)
	}
	for _, want := range []string{id, "root " + searchRoot, `handle "alice"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
	if strings.Contains(err.Error(), messageRoot) {
		t.Errorf("searched wrong message root: %v", err)
	}
	if inboxCount(t, messageRoot, "bob") != 0 || inboxCount(t, searchRoot, "bob") != 0 {
		t.Fatal("failed lookup delivered a reply")
	}
}
