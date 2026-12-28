package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func newCleanupMailboxRoot(t *testing.T, handle string) string {
	t.Helper()
	rootPath := t.TempDir()
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := root.EnsureAgentDirs(handle); err != nil {
		t.Fatal(err)
	}
	return rootPath
}

func writeCleanupPictureQuestion(t *testing.T, root, recipient, id, image string) {
	t.Helper()
	message := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: id, From: "alice", To: []string{recipient},
		Kind: format.KindQuestion, Created: time.Now().UTC().Format(time.RFC3339Nano),
	}, Body: "Choose\n[image: " + image + "]"}
	data, err := message.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, recipient), id+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupMailboxKeepsPictureNamedByUnreadQuestion(t *testing.T) {
	root := newCleanupMailboxRoot(t, "alice")
	delivery := openDeliveryRootForCLITest(t, root)
	if err := delivery.EnsureAgentDirs(reservedHumanHandle); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(fsq.AgentRemoteFiles(root, "alice"), "question.png")
	if err := os.MkdirAll(filepath.Dir(image), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(image, []byte("picture"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeCleanupPictureQuestion(t, root, reservedHumanHandle, "question", image)
	err := runCleanup([]string{"--mailbox", "alice", "--root", root, "--yes", "--json"})
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("cleanup removed a referenced sender mailbox: %v", err)
	}
	if _, err := os.Stat(image); err != nil {
		t.Fatalf("referenced picture missing: %v", err)
	}
}

func TestCleanupMailboxKeepsPictureNamedByReadOpenQuestion(t *testing.T) {
	root := newCleanupMailboxRoot(t, "alice")
	delivery := openDeliveryRootForCLITest(t, root)
	if err := delivery.EnsureAgentDirs(reservedHumanHandle); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(fsq.AgentRemoteFiles(root, "alice"), "legacy.png")
	if err := os.MkdirAll(filepath.Dir(image), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(image, []byte("picture"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeCleanupPictureQuestion(t, root, reservedHumanHandle, "question", image)
	if err := os.Rename(
		filepath.Join(fsq.AgentInboxNew(root, reservedHumanHandle), "question.md"),
		filepath.Join(fsq.AgentInboxCur(root, reservedHumanHandle), "question.md"),
	); err != nil {
		t.Fatal(err)
	}
	err := runCleanup([]string{"--mailbox", "alice", "--root", root, "--yes", "--json"})
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("cleanup removed a read-open question's legacy attachment: %v", err)
	}
	if !strings.Contains(err.Error(), "answer") {
		t.Fatalf("read-open refusal does not name the answer action: %v", err)
	}
	if _, err := os.Stat(image); err != nil {
		t.Fatalf("read-open question picture missing: %v", err)
	}
}

func TestCleanupMailboxRemovesEmptyMailboxThenReportsAbsent(t *testing.T) {
	rootPath := newCleanupMailboxRoot(t, "chat-1")
	// Read history in inbox/cur goes with the mailbox; only unread mail blocks.
	read := filepath.Join(fsq.AgentBase(rootPath, "chat-1"), "inbox", "cur", "read.md")
	if err := os.WriteFile(read, []byte("read"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--mailbox", "chat-1", "--root", rootPath, "--yes", "--json"}

	stdout, _, err := captureEnvOutput(t, func() error { return runCleanup(args) })
	if err != nil {
		t.Fatalf("cleanup --mailbox: %v", err)
	}
	var report mailboxCleanupReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil || !report.Removed || report.Absent {
		t.Fatalf("first report=%s err=%v", stdout, err)
	}
	if _, err := os.Lstat(fsq.AgentBase(rootPath, "chat-1")); !os.IsNotExist(err) {
		t.Fatalf("mailbox after cleanup: %v", err)
	}
	if entries, err := os.ReadDir(filepath.Join(rootPath, "agents")); err != nil || len(entries) != 0 {
		t.Fatalf("agents dir after cleanup = %v, %v", entries, err)
	}

	stdout, _, err = captureEnvOutput(t, func() error { return runCleanup(args) })
	if err != nil {
		t.Fatalf("second cleanup --mailbox: %v", err)
	}
	report = mailboxCleanupReport{}
	if err := json.Unmarshal([]byte(stdout), &report); err != nil || report.Removed || !report.Absent {
		t.Fatalf("second report=%s err=%v", stdout, err)
	}
}

func TestCleanupMailboxRefusesMailboxHoldingMail(t *testing.T) {
	for _, test := range []struct {
		name, dir, refusal string
		commands           [][]string // ROOT stands for the queue root
	}{
		// Review finding: the drain command had an unquoted root.
		{"unread mail", "inbox/new", mailboxRefusalMail, [][]string{{"amq", "drain", "--root", "ROOT", "--me", "chat-1", "--for-turn"}}},
		// agent-message-queue-5tct: these commands had an unquoted root too.
		{"dead letter", "dlq/new", mailboxRefusalDLQ, [][]string{{"amq", "dlq", "list", "--root", "ROOT", "--me", "chat-1"}, {"amq", "dlq", "purge", "--root", "ROOT", "--me", "chat-1"}}},
		{"unfinished write", "inbox/tmp", mailboxRefusalMail, [][]string{{"amq", "cleanup", "--root", "ROOT", "--tmp-older-than", "1h"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			rootPath := filepath.Join(t.TempDir(), "owner's queue")
			if err := os.Rename(newCleanupMailboxRoot(t, "chat-1"), rootPath); err != nil {
				t.Fatal(err)
			}
			message := filepath.Join(fsq.AgentBase(rootPath, "chat-1"), filepath.FromSlash(test.dir), "pending.md")
			if err := os.WriteFile(message, []byte("pending"), 0o600); err != nil {
				t.Fatal(err)
			}

			stdout, _, err := captureEnvOutput(t, func() error {
				return runCleanup([]string{"--mailbox", "chat-1", "--root", rootPath, "--yes", "--json"})
			})
			if GetExitCode(err) != ExitActionRequired {
				t.Fatalf("cleanup --mailbox exit=%d err=%v", GetExitCode(err), err)
			}
			var report mailboxCleanupReport
			if err := json.Unmarshal([]byte(stdout), &report); err != nil {
				t.Fatalf("report=%s err=%v", stdout, err)
			}
			if report.Removed || report.Refusal != test.refusal {
				t.Fatalf("report=%s", stdout)
			}
			for _, argv := range test.commands {
				argv[slices.Index(argv, "ROOT")] = report.Root
				if command := newWakeRemedy(argv...).String(); !strings.Contains(err.Error(), "run "+command+" ") {
					t.Fatalf("refusal = %v, want %s", err, command)
				}
			}
			if _, err := os.Lstat(message); err != nil {
				t.Fatalf("message after refusal: %v", err)
			}
		})
	}
}

func TestCleanupMailboxFinishesInterruptedRemoval(t *testing.T) {
	rootPath := t.TempDir()
	orphan := filepath.Join(rootPath, fsq.MailboxRemovalDir, "chat-1-0123456789abcdef01234567")
	for _, leaf := range fsq.RequiredMailboxLeaves() {
		if err := os.MkdirAll(filepath.Join(orphan, filepath.FromSlash(string(leaf))), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	stdout, _, err := captureEnvOutput(t, func() error {
		return runCleanup([]string{"--mailbox", "chat-1", "--root", rootPath, "--yes", "--json"})
	})
	if err != nil {
		t.Fatalf("cleanup --mailbox: %v", err)
	}
	var report mailboxCleanupReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil || !report.Absent || report.Removed ||
		len(report.Recovered) != 1 || filepath.Base(report.Recovered[0]) != filepath.Base(orphan) {
		t.Fatalf("report=%s err=%v", stdout, err)
	}
	if _, err := os.Lstat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan after cleanup: %v", err)
	}
}
