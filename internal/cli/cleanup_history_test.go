package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/receipt"
)

// validHistoryMessage is a message whose header parses.
const validHistoryMessage = "---json\n{\"schema\":1}\n---\nx\n"

// Review of #1984 found standing orders and unlabeled withdrawals deleted.
// Each real label is independent; one direct-ref pass covers reply ancestors.
func TestCleanupHistoryKeepsPinnedAndStandingOrders(t *testing.T) {
	for _, mode := range []string{"age", "size"} {
		t.Run(mode, func(t *testing.T) {
			root := newCleanupMailboxRoot(t, "claude")
			base := fsq.AgentBase(root, "claude")
			freshID, err := format.NewMessageID(time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			messages := []struct {
				id, labels, refs, body string
			}{
				{"2026-01-01T00-00-00.000Z_pid1_pin", "pinned", "", "keep\n"},
				{"2026-02-01T00-00-00.000Z_pid1_add", "standing-order", "2026-01-01T00-00-00.000Z_pid1_pin", "[image: note.png]\n"},
				{"2026-03-01T00-00-00.000Z_pid1_withdraw", "", "2026-02-01T00-00-00.000Z_pid1_add", "withdrawn without a label\n"},
				{"2026-04-01T00-00-00.000Z_pid1_withdraw_labeled", "standing-order-withdrawn", "", "withdrawn\n"},
				{"2026-05-01T00-00-00.000Z_pid1_ordinary", "pinned-old", "", "ordinary\n"},
				{"2026-06-01T00-00-00.000Z_pid1_manual_descendant", "", "2026-03-01T00-00-00.000Z_pid1_withdraw", "send --refs, not a reply chain\n"},
				{freshID, "decision", "", "fresh\n"},
			}
			keptIDs := []string{messages[0].id, messages[1].id, messages[2].id, messages[3].id, freshID}
			removedIDs := []string{messages[4].id, messages[5].id}
			for _, message := range messages {
				labels := strings.Fields(message.labels)
				refs := []string{}
				if message.refs != "" {
					refs = []string{message.refs}
				}
				data, err := (format.Message{Header: format.Header{Schema: 1, ID: message.id, From: "owner", To: []string{"claude"}, Created: "2026-03-01T00:00:00Z", Kind: format.KindDecision, Labels: labels, Refs: refs}, Body: message.body}).Marshal()
				if err != nil {
					t.Fatal(err)
				}
				for _, dir := range []string{fsq.AgentInboxCur(root, "claude"), fsq.AgentOutboxSent(root, "claude")} {
					if err := os.WriteFile(filepath.Join(dir, message.id+".md"), data, 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			receiptPath := filepath.Join(fsq.AgentReceipts(root, "claude"), receipt.Filename(messages[1].id, "claude", receipt.StageDrained))
			if err := os.MkdirAll(filepath.Dir(receiptPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(receiptPath, []byte("receipt"), 0o600); err != nil {
				t.Fatal(err)
			}
			image := filepath.Join(base, "remote-files", "note.png")
			if err := os.MkdirAll(filepath.Dir(image), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(image, []byte("image"), 0o600); err != nil {
				t.Fatal(err)
			}
			old := time.Now().Add(-2 * time.Hour)
			if err := os.Chtimes(image, old, old); err != nil {
				t.Fatal(err)
			}
			args := []string{"--history-older-than", "1h", "--yes"}
			if mode == "size" {
				var capBytes int64
				for _, dir := range []string{fsq.AgentInboxCur(root, "claude"), fsq.AgentOutboxSent(root, "claude")} {
					for _, id := range keptIDs {
						info, err := os.Stat(filepath.Join(dir, id+".md"))
						if err != nil {
							t.Fatal(err)
						}
						capBytes += info.Size()
					}
				}
				imageInfo, err := os.Stat(image)
				if err != nil {
					t.Fatal(err)
				}
				capBytes += imageInfo.Size()
				receiptInfo, err := os.Stat(receiptPath)
				if err != nil {
					t.Fatal(err)
				}
				capBytes += receiptInfo.Size()
				args = []string{"--history-max-size", fmt.Sprintf("%dB", capBytes), "--yes"}
			}
			if _, _, err := captureEnvOutput(t, func() error { return runCleanup(append(args, "--root", root)) }); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{fsq.AgentInboxCur(root, "claude"), fsq.AgentOutboxSent(root, "claude")} {
				for _, id := range keptIDs {
					if _, err := os.Stat(filepath.Join(dir, id+".md")); err != nil {
						t.Errorf("kept %s: %v", id, err)
					}
				}
				for _, id := range removedIDs {
					if _, err := os.Stat(filepath.Join(dir, id+".md")); !os.IsNotExist(err) {
						t.Errorf("ordinary or manual descendant %s remains in %s", id, dir)
					}
				}
			}
			if _, err := os.Stat(image); err != nil {
				t.Errorf("pinned image: %v", err)
			}
			if _, err := os.Stat(receiptPath); err != nil {
				t.Errorf("pinned receipt: %v", err)
			}
		})
	}
}

// cleanup with a size policy brings each mailbox's history under the size it
// is given, oldest first, and leaves unread mail (unbounded mailboxes: 13.4k
// read, 14.7k sent and 13.5k receipt files in one mailbox, bead
// agent-message-queue-9df).
func TestCleanupHistoryMaxSizeRemovesOldestHistory(t *testing.T) {
	rootPath := newCleanupMailboxRoot(t, "claude")
	base := fsq.AgentBase(rootPath, "claude")
	files := map[string]string{
		"inbox/cur/2026-01-01T00-00-00.000Z_pid1_a.md":                   validHistoryMessage,
		"outbox/sent/2026-01-02T00-00-00.000Z_pid1_b.md":                 validHistoryMessage,
		"receipts/2026-01-03T00-00-00.000Z_pid1_c__claude__drained.json": "receipt1",
		"inbox/cur/2026-02-01T00-00-00.000Z_pid1_d.md":                   validHistoryMessage,
		"inbox/new/2025-01-01T00-00-00.000Z_pid1_e.md":                   "unread!!",
		"remote-files/" + strings.Repeat("f", 64) + ".png":               "an image",
	}
	for rel, body := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(base, rel)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(base, "remote-files", strings.Repeat("f", 64)+".png"), old, old); err != nil {
		t.Fatal(err)
	}
	if _, _, err := captureEnvOutput(t, func() error {
		return runCleanup([]string{"--history-max-size", "30B", "--root", rootPath, "--yes"})
	}); err != nil {
		t.Fatalf("cleanup --history-max-size: %v", err)
	}
	for rel := range files {
		_, err := os.Lstat(filepath.Join(base, rel))
		kept := strings.Contains(rel, "2026-02-01") || strings.HasPrefix(rel, "inbox/new")
		if kept != (err == nil) {
			t.Fatalf("%s kept=%v, want %v", rel, err == nil, kept)
		}
	}
}

// History cleanup keeps a read review request nobody answered, so thread open
// still lists it (a 3-day-old open review request removed by
// --history-max-size 1B, review of bead agent-message-queue-9df).
func TestCleanupHistoryKeepsOpenObligations(t *testing.T) {
	for _, key := range []string{envRoot, envBaseRoot, envSession, envRootID, envBaseRootID, envMe} {
		t.Setenv(key, "")
	}
	base := filepath.Join(t.TempDir(), defaultCoopRoot)
	ids, _ := writeThreadOpenMessages(t, base, []threadOpenMessage{{name: "rr", from: "alpha@s1", to: "beta@s1", kind: format.KindReviewRequest}}, func(int, threadOpenMessage) time.Time {
		return time.Now().UTC().Add(-3 * 24 * time.Hour)
	})
	s1 := filepath.Join(base, "s1")
	if err := os.Rename(filepath.Join(fsq.AgentInboxNew(s1, "beta"), ids["rr"]+".md"), filepath.Join(fsq.AgentInboxCur(s1, "beta"), ids["rr"]+".md")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := captureEnvOutput(t, func() error {
		return runCleanup([]string{"--history-max-size", "1B", "--root", s1, "--yes"})
	}); err != nil {
		t.Fatal(err)
	}
	if after := runThreadOpenJSON(t, base); len(after.Obligations) != 1 {
		t.Fatalf("open obligations after cleanup = %d, want 1", len(after.Obligations))
	}
}

// Dispatch review finding 8: history cleanup erased completed assignments.
func TestCleanupHistoryKeepsCompletedWorkThreads(t *testing.T) {
	for _, policy := range [][]string{{"--history-older-than", "1h"}, {"--history-max-size", "1B"}} {
		t.Run(policy[0], func(t *testing.T) {
			root := initializedSendMailboxRoot(t, "lead", "seat")
			start := time.Now().UTC().Add(-24 * time.Hour)
			ids, _ := writeThreadOpenMessages(t, root, []threadOpenMessage{
				{name: "assignment", from: "lead", to: "seat", kind: format.KindTodo, thread: "work/parser"},
				{name: "completion", from: "seat", to: "lead", kind: format.KindStatus, labels: []string{"done"}, refs: []string{"assignment"}, thread: "work/parser"},
			}, func(i int, _ threadOpenMessage) time.Time { return start.Add(time.Duration(i) * time.Second) })
			copies := []string{}
			for _, m := range []struct{ id, from, to string }{{ids["assignment"], "lead", "seat"}, {ids["completion"], "seat", "lead"}} {
				name := m.id + ".md"
				read := filepath.Join(fsq.AgentInboxCur(root, m.to), name)
				if err := os.Rename(filepath.Join(fsq.AgentInboxNew(root, m.to), name), read); err != nil {
					t.Fatal(err)
				}
				copies = append(copies, read, filepath.Join(fsq.AgentOutboxSent(root, m.from), name))
			}
			if _, _, err := captureEnvOutput(t, func() error { return runCleanup(append(policy, "--root", root, "--yes")) }); err != nil {
				t.Fatal(err)
			}
			for _, path := range copies {
				if _, err := os.Stat(path); err != nil {
					t.Errorf("work thread copy after cleanup: %v", err)
				}
			}
		})
	}
}

// Outside review 2026-12-06 finding 1: bridged header IDs differ from
// transfer-derived occurrence and receipt filenames; both must stay protected.
func TestCleanupHistoryKeepsUnresolvedBridgedObligation(t *testing.T) {
	for _, key := range []string{envRoot, envBaseRoot, envSession, envRootID, envBaseRootID, envMe} {
		t.Setenv(key, "")
	}
	base := filepath.Join(t.TempDir(), defaultCoopRoot)
	ids, _ := writeThreadOpenMessages(t, base, []threadOpenMessage{
		{name: "q", from: "alpha@s1", to: "beta@s1", kind: format.KindQuestion},
		{name: "s", from: "beta@s1", to: "alpha@s1", kind: format.KindStatus, refs: []string{"q"}},
	}, func(i int, _ threadOpenMessage) time.Time {
		return time.Now().UTC().Add(-3*24*time.Hour + time.Duration(i)*time.Minute)
	})
	s1 := filepath.Join(base, "s1")
	if err := os.Rename(
		filepath.Join(fsq.AgentInboxNew(s1, "alpha"), ids["s"]+".md"),
		filepath.Join(fsq.AgentInboxCur(s1, "alpha"), ids["s"]+".md"),
	); err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(fsq.AgentInboxNew(s1, "beta"), ids["q"]+".md")
	msg, err := format.ReadMessageFile(original)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(fsq.AgentOutboxSent(s1, "alpha"), ids["q"]+".md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(original); err != nil {
		t.Fatal(err)
	}
	stored := filepath.Base(bridge.TransferFilename("source", bridge.DeriveTransferID("source", "alpha", ids["q"], "dest:beta")))
	path := filepath.Join(fsq.AgentInboxCur(s1, "beta"), stored)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	msg.Body = "[image: " + filepath.Join(fsq.AgentRemoteFiles(s1, "beta"), "evidence.png") + "]\n"
	data, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	receiptPath := filepath.Join(fsq.AgentReceipts(s1, "beta"), receipt.Filename(fsq.HistoryID(stored), "beta", receipt.StageDrained))
	imagePath := filepath.Join(fsq.AgentRemoteFiles(s1, "beta"), "evidence.png")
	if err := os.MkdirAll(fsq.AgentRemoteFiles(s1, "beta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fsq.AgentReceipts(s1, "beta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(receiptPath, []byte("receipt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imagePath, []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, large := range []string{
		filepath.Join(fsq.AgentOutboxSent(s1, "beta"), ids["s"]+".md"),
		filepath.Join(fsq.AgentInboxCur(s1, "alpha"), ids["s"]+".md"),
	} {
		f, err := os.OpenFile(large, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(strings.Repeat("x", 8192)); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if _, stderr, err := captureEnvOutput(t, func() error {
		return runCleanup([]string{"--history-max-size", "4KB", "--root", s1, "--yes"})
	}); err != nil {
		t.Fatalf("cleanup error=%v stderr=%s", err, stderr)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("open bridged occurrence missing after cleanup: %v", err)
	}
	for _, kept := range []string{receiptPath, imagePath} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("associated file %s missing: %v", kept, err)
		}
	}
	if after := runThreadOpenJSON(t, base); len(after.Obligations) != 1 {
		t.Fatalf("obligations after cleanup=%+v", after.Obligations)
	}
}

// History cleanup also keeps the status reply that acknowledges an open
// question, in the same session and across sessions, so thread open still
// shows it acknowledged (an acknowledged question turned pending after
// --history-max-size 1B, review of bead agent-message-queue-9df).
func TestCleanupHistoryKeepsRepliesToOpenObligations(t *testing.T) {
	for _, key := range []string{envRoot, envBaseRoot, envSession, envRootID, envBaseRootID, envMe} {
		t.Setenv(key, "")
	}
	for _, session := range []string{"s1", "s2"} {
		base := filepath.Join(t.TempDir(), defaultCoopRoot)
		start := time.Now().UTC().Add(-3 * 24 * time.Hour)
		ids, _ := writeThreadOpenMessages(t, base, []threadOpenMessage{
			{name: "q", from: "alpha@s1", to: "beta@" + session, kind: format.KindQuestion},
			{name: "st", from: "beta@" + session, to: "alpha@s1", kind: format.KindStatus, refs: []string{"q"}},
		}, func(i int, _ threadOpenMessage) time.Time { return start.Add(time.Duration(i) * time.Hour) })
		s1, rs := filepath.Join(base, "s1"), filepath.Join(base, session)
		for _, move := range [][3]string{{rs, "beta", ids["q"]}, {s1, "alpha", ids["st"]}} {
			if err := os.Rename(filepath.Join(fsq.AgentInboxNew(move[0], move[1]), move[2]+".md"), filepath.Join(fsq.AgentInboxCur(move[0], move[1]), move[2]+".md")); err != nil {
				t.Fatal(err)
			}
		}
		for _, root := range []string{s1, rs} {
			if _, _, err := captureEnvOutput(t, func() error {
				return runCleanup([]string{"--history-max-size", "1B", "--root", root, "--yes"})
			}); err != nil {
				t.Fatal(err)
			}
		}
		if after := runThreadOpenJSON(t, base); len(after.Obligations) != 1 || after.Obligations[0].State != "acknowledged" {
			t.Fatalf("%s: obligations after cleanup = %+v, want one acknowledged", session, after.Obligations)
		}
	}
}

// Review of the disk bounds, round 1, finding 1: history cleanup deleted a
// corrupt message, a dead-letter receipt and a fetched remote file that
// unread mail names.
func TestCleanupHistoryKeepsCorruptDeadLetterReceiptAndReferencedRemoteFile(t *testing.T) {
	rootPath := newCleanupMailboxRoot(t, "claude")
	base := fsq.AgentBase(rootPath, "claude")
	image := filepath.Join(base, "remote-files", strings.Repeat("f", 64)+".png")
	files := map[string]string{
		"inbox/new/2026-01-04T00-00-00.000Z_pid1_d.md":                   "---json\n{\"schema\":1}\n---\nsee\n\n[image: " + image + "]\n",
		"inbox/cur/2026-01-01T00-00-00.000Z_pid1_a.md":                   "not a message",
		"receipts/2026-01-02T00-00-00.000Z_pid1_b__claude__dlq.json":     "dlq receipt",
		"receipts/2026-01-03T00-00-00.000Z_pid1_c__claude__drained.json": "drained",
		"remote-files/" + strings.Repeat("f", 64) + ".png":               "an image",
	}
	for rel, body := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(base, rel)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := captureEnvOutput(t, func() error {
		return runCleanup([]string{"--history-max-size", "1B", "--history-older-than", "1h", "--root", rootPath, "--yes"})
	}); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	for rel := range files {
		_, err := os.Lstat(filepath.Join(base, rel))
		if kept := !strings.Contains(rel, "drained"); kept != (err == nil) {
			t.Fatalf("%s kept=%v, want %v", rel, err == nil, kept)
		}
	}
}

func TestCleanupHistoryDeletesOnlyConfirmedEligibleFiles(t *testing.T) {
	root := newCleanupMailboxRoot(t, "alice")
	delivery := openDeliveryRootForCLITest(t, root)
	if err := delivery.EnsureAgentDirs(reservedHumanHandle); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(fsq.AgentRemoteFiles(root, "alice"), "confirmed.png")
	if err := os.MkdirAll(filepath.Dir(image), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(image, []byte("picture"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldID := "2020-01-01T00-00-00.000Z_pid1_old"
	unread := filepath.Join(fsq.AgentInboxNew(root, "alice"), oldID+".md")
	if err := os.WriteFile(unread, []byte(validHistoryMessage), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(fsq.AgentFollowUps(root, "alice"), "old.bad")
	if err := os.MkdirAll(filepath.Dir(bad), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad, []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	for _, path := range []string{image, bad} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}

	stdoutR, stdoutW, _ := os.Pipe()
	stdinR, stdinW, _ := os.Pipe()
	oldStdout, oldStdin := os.Stdout, os.Stdin
	os.Stdout, os.Stdin = stdoutW, stdinR
	defer func() {
		os.Stdout, os.Stdin = oldStdout, oldStdin
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		_ = stdinR.Close()
		_ = stdinW.Close()
	}()
	done := make(chan error, 1)
	go func() { done <- runCleanup([]string{"--history-older-than", "1h", "--root", root}) }()
	prompt := make(chan string, 1)
	go func() {
		var text strings.Builder
		buf := make([]byte, 1)
		for !strings.Contains(text.String(), "Delete 2") {
			n, err := stdoutR.Read(buf)
			if err != nil {
				return
			}
			text.Write(buf[:n])
		}
		prompt <- text.String()
	}()
	select {
	case <-prompt:
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup confirmation did not arrive")
	}
	moved := filepath.Join(fsq.AgentInboxCur(root, "alice"), oldID+".md")
	if err := os.Rename(unread, moved); err != nil {
		t.Fatal(err)
	}
	writeCleanupPictureQuestion(t, root, reservedHumanHandle, "during-cleanup", image)
	if _, err := stdinW.WriteString("y\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup did not finish")
	}
	if _, err := os.Stat(image); err != nil {
		t.Fatalf("picture named during confirmation missing: %v", err)
	}
	if _, err := os.Stat(moved); err != nil {
		t.Fatalf("unconfirmed read message removed: %v", err)
	}
	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Fatalf("confirmed quarantined follow-up kept: %v", err)
	}
}

func TestCleanupHistoryUnreadableDLQNamesFileAndRemedy(t *testing.T) {
	root := newCleanupMailboxRoot(t, "alice")
	path := filepath.Join(fsq.AgentBase(root, "alice"), "dlq", "new", "corrupt.md")
	if err := os.WriteFile(path, []byte("not a message"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runCleanup([]string{"--root", root, "--history-older-than", "1h", "--yes"})
	if err == nil || !strings.Contains(err.Error(), "corrupt.md") || !strings.Contains(err.Error(), "run "+newWakeRemedy("amq", "dlq", "list", "--root", root, "--me", "alice").String()+" ") ||
		!strings.Contains(err.Error(), " "+newWakeRemedy("amq", "dlq", "purge", "--root", root, "--me", "alice").String()+" ") {
		t.Fatalf("unreadable DLQ error lacks file and remedy: %v", err)
	}
}

func TestCleanupHistoryKeepsTolerantStoredPictureReferences(t *testing.T) {
	for name, body := range map[string]string{
		"relative whole-line":        "[image: agents/user/remote-files/legacy.png]",
		"legacy absolute whole-line": "[image: /private/queue/agents/user/remote-files/legacy.png]",
		"inline historical":          "Before [image: agents/user/remote-files/legacy.png] after",
		"native separators":          `[image: C:\private\queue\agents\user\remote-files\legacy.png]`,
	} {
		t.Run(name, func(t *testing.T) {
			root := newCleanupMailboxRoot(t, reservedHumanHandle)
			image := filepath.Join(fsq.AgentRemoteFiles(root, reservedHumanHandle), "legacy.png")
			if err := os.MkdirAll(filepath.Dir(image), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(image, []byte("picture"), 0o600); err != nil {
				t.Fatal(err)
			}
			old := time.Now().Add(-2 * time.Hour)
			if err := os.Chtimes(image, old, old); err != nil {
				t.Fatal(err)
			}
			message := format.Message{Header: format.Header{
				Schema: format.CurrentSchema, ID: "legacy", From: "alice", To: []string{reservedHumanHandle},
				Kind: format.KindQuestion, Created: time.Now().UTC().Format(time.RFC3339Nano),
			}, Body: body}
			data, err := message.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, reservedHumanHandle), "legacy.md"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := runCleanup([]string{"--root", root, "--history-older-than", "1h", "--yes"}); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(image); err != nil {
				t.Fatalf("stored reference did not protect picture: %v", err)
			}
		})
	}
}

func TestCleanupHistoryKeepsRetryableDLQPicture(t *testing.T) {
	root := newCleanupMailboxRoot(t, "alice")
	image := filepath.Join(fsq.AgentRemoteFiles(root, "alice"), "retry.png")
	if err := os.MkdirAll(filepath.Dir(image), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(image, []byte("picture"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeCleanupPictureQuestion(t, root, "alice", "retry", image)
	if _, err := fsq.MoveToDLQ(openDeliveryRootForCLITest(t, root), "alice", "retry.md", "retry", "parse_error", "test"); err != nil {
		t.Fatal(err)
	}
	if err := runCleanup([]string{"--history-max-size", "1B", "--root", root, "--yes"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(image); err != nil {
		t.Fatalf("retryable DLQ picture missing: %v", err)
	}
}

// Review of the disk bounds, round 1, finding 5: size cleanup deleted the
// answer of a question while a copy of the question stayed, so the question
// looked open again.
func TestCleanupHistoryKeepsAReplyWhileItsParentStays(t *testing.T) {
	for _, key := range []string{envRoot, envBaseRoot, envSession, envRootID, envBaseRootID, envMe} {
		t.Setenv(key, "")
	}
	base := filepath.Join(t.TempDir(), defaultCoopRoot)
	start := time.Now().UTC().Add(-3 * 24 * time.Hour)
	ids, _ := writeThreadOpenMessages(t, base, []threadOpenMessage{
		{name: "q", from: "alpha@s1", to: "beta@s1,gamma@s1", kind: format.KindQuestion, thread: "work"},
		{name: "long", from: "beta@s1", to: "alpha@s1", kind: format.KindAnswer, thread: "work", refs: []string{"q"}},
		{name: "short", from: "gamma@s1", to: "alpha@s1", kind: format.KindAnswer, thread: "work", refs: []string{"q"}},
	}, func(i int, _ threadOpenMessage) time.Time { return start.Add(time.Duration(i) * time.Hour) })
	s1 := filepath.Join(base, "s1")
	for _, move := range [][2]string{{"beta", "q"}, {"gamma", "q"}, {"alpha", "long"}, {"alpha", "short"}} {
		if err := os.Rename(filepath.Join(fsq.AgentInboxNew(s1, move[0]), ids[move[1]]+".md"), filepath.Join(fsq.AgentInboxCur(s1, move[0]), ids[move[1]]+".md")); err != nil {
			t.Fatal(err)
		}
	}
	// beta's long answer pushes alpha's and beta's mailboxes past the bound;
	// gamma's mailbox, which keeps a copy of the question, stays under it.
	for _, path := range []string{filepath.Join(fsq.AgentOutboxSent(s1, "beta"), ids["long"]+".md"), filepath.Join(fsq.AgentInboxCur(s1, "alpha"), ids["long"]+".md")} {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(strings.Repeat("x", 8192))
		_ = f.Close()
	}
	if after := runThreadOpenJSON(t, base); len(after.Obligations) != 0 {
		t.Fatalf("obligations before cleanup = %+v, want none", after.Obligations)
	}
	if _, _, err := captureEnvOutput(t, func() error {
		return runCleanup([]string{"--history-max-size", "4KB", "--root", s1, "--yes"})
	}); err != nil {
		t.Fatal(err)
	}
	if after := runThreadOpenJSON(t, base); len(after.Obligations) != 0 {
		t.Fatalf("obligations after cleanup = %+v, want none", after.Obligations)
	}
}

// Review of the disk bounds, round 2, finding 1: keeping replies whose
// parent stays was transitive, so a chain of plain replies under one kept
// copy of its first message outgrew the size bound.
func TestCleanupHistoryCutsAPlainReplyChainToTheBound(t *testing.T) {
	for _, key := range []string{envRoot, envBaseRoot, envSession, envRootID, envBaseRootID, envMe} {
		t.Setenv(key, "")
	}
	base := filepath.Join(t.TempDir(), defaultCoopRoot)
	start := time.Now().UTC().Add(-3 * 24 * time.Hour)
	chain := []threadOpenMessage{{name: "m0", from: "alpha@s1", to: "beta@s1,gamma@s1", kind: format.KindStatus, thread: "chain"}}
	for i := 1; i < 10; i++ {
		from, to := "beta@s1", "alpha@s1"
		if i%2 == 0 {
			from, to = to, from
		}
		chain = append(chain, threadOpenMessage{name: fmt.Sprintf("m%d", i), from: from, to: to, kind: format.KindStatus, thread: "chain", refs: []string{fmt.Sprintf("m%d", i-1)}})
	}
	ids, _ := writeThreadOpenMessages(t, base, chain, func(i int, _ threadOpenMessage) time.Time { return start.Add(time.Duration(i) * time.Hour) })
	s1 := filepath.Join(base, "s1")
	for _, agent := range []string{"alpha", "beta", "gamma"} {
		for _, id := range ids {
			from := filepath.Join(fsq.AgentInboxNew(s1, agent), id+".md")
			if _, err := os.Stat(from); err == nil {
				if err := os.Rename(from, filepath.Join(fsq.AgentInboxCur(s1, agent), id+".md")); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	const bound = 2048
	if _, _, err := captureEnvOutput(t, func() error {
		return runCleanup([]string{"--history-max-size", fmt.Sprintf("%dB", bound), "--root", s1, "--yes"})
	}); err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, dir := range []string{fsq.AgentInboxCur(s1, "alpha"), fsq.AgentOutboxSent(s1, "alpha")} {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if info, err := e.Info(); err == nil {
				total += info.Size()
			}
		}
	}
	if total > bound {
		t.Fatalf("alpha keeps %d bytes of a plain reply chain, want at most %d", total, bound)
	}
}

// Review of the disk bounds, round 3, finding 1: size cleanup kept the
// closing answer but removed the status between it and the question, so the
// answer's lineage broke and the question looked open again.
func TestCleanupHistoryKeepsThePathToAClosingAnswer(t *testing.T) {
	for _, bridged := range []bool{false, true} {
		name := "ordinary filename"
		if bridged {
			name = "bridged opener"
		}
		t.Run(name, func(t *testing.T) {
			for _, key := range []string{envRoot, envBaseRoot, envSession, envRootID, envBaseRootID, envMe} {
				t.Setenv(key, "")
			}
			base := filepath.Join(t.TempDir(), defaultCoopRoot)
			start := time.Now().UTC().Add(-3 * 24 * time.Hour)
			ids, _ := writeThreadOpenMessages(t, base, []threadOpenMessage{
				{name: "q", from: "alpha@s1", to: "beta@s1,delta@s1", kind: format.KindQuestion, thread: "work"},
				{name: "d", from: "delta@s1", to: "alpha@s1", kind: format.KindAnswer, thread: "work", refs: []string{"q"}},
				{name: "s", from: "beta@s1", to: "alpha@s1", kind: format.KindStatus, thread: "work", refs: []string{"q"}},
				{name: "r", from: "beta@s1", to: "alpha@s1", kind: format.KindAnswer, thread: "work", refs: []string{"s"}},
			}, func(i int, _ threadOpenMessage) time.Time { return start.Add(time.Duration(i) * time.Hour) })
			s1 := filepath.Join(base, "s1")
			for _, move := range [][2]string{{"beta", "q"}, {"delta", "q"}, {"alpha", "d"}, {"alpha", "s"}, {"alpha", "r"}} {
				if err := os.Rename(filepath.Join(fsq.AgentInboxNew(s1, move[0]), ids[move[1]]+".md"), filepath.Join(fsq.AgentInboxCur(s1, move[0]), ids[move[1]]+".md")); err != nil {
					t.Fatal(err)
				}
			}
			if bridged {
				original := filepath.Join(fsq.AgentInboxCur(s1, "delta"), ids["q"]+".md")
				stored := filepath.Base(bridge.TransferFilename("source", bridge.DeriveTransferID("source", "alpha", ids["q"], "dest:delta")))
				if err := os.Rename(original, filepath.Join(filepath.Dir(original), stored)); err != nil {
					t.Fatal(err)
				}
			}
			// The long answer pushes alpha's and beta's mailboxes past a bound that
			// delta's mailbox, which keeps the question, fits.
			for _, path := range []string{filepath.Join(fsq.AgentOutboxSent(s1, "beta"), ids["r"]+".md"), filepath.Join(fsq.AgentInboxCur(s1, "alpha"), ids["r"]+".md")} {
				f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = f.WriteString(strings.Repeat("x", 8192))
				_ = f.Close()
			}
			var bound int64
			kept := filepath.Join(fsq.AgentInboxCur(s1, "delta"), ids["q"]+".md")
			if bridged {
				stored := filepath.Base(bridge.TransferFilename("source", bridge.DeriveTransferID("source", "alpha", ids["q"], "dest:delta")))
				kept = filepath.Join(filepath.Dir(kept), stored)
			}
			for _, path := range []string{kept, filepath.Join(fsq.AgentOutboxSent(s1, "delta"), ids["d"]+".md")} {
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				bound += info.Size()
			}
			if after := runThreadOpenJSON(t, base); len(after.Obligations) != 0 {
				t.Fatalf("obligations before cleanup = %+v, want none", after.Obligations)
			}
			if _, _, err := captureEnvOutput(t, func() error {
				cleanupRoot := s1
				if bridged {
					t.Chdir(filepath.Dir(s1))
					cleanupRoot = filepath.Base(s1)
				}
				return runCleanup([]string{"--history-max-size", fmt.Sprintf("%dB", bound), "--root", cleanupRoot, "--yes"})
			}); err != nil {
				t.Fatal(err)
			}
			if after := runThreadOpenJSON(t, base); len(after.Obligations) != 0 {
				t.Fatalf("obligations after cleanup = %+v, want none", after.Obligations)
			}
		})
	}
}

// A request whose earlier message one cleanup removed stays as it was at the
// next cleanup: an open request is kept, and the answer that closed one is
// kept while the request has a copy, so amq owner list does not show it again.
func TestCleanupHistoryKeepsARequestWhoseEarlierMessageItRemoved(t *testing.T) {
	for _, answered := range []bool{true, false} {
		name := "open question"
		if answered {
			name = "answered question"
		}
		t.Run(name, func(t *testing.T) {
			for _, key := range []string{envRoot, envBaseRoot, envSession, envRootID, envBaseRootID, envMe} {
				t.Setenv(key, "")
			}
			base := filepath.Join(t.TempDir(), defaultCoopRoot)
			start := time.Now().UTC().Add(-3 * 24 * time.Hour)
			messages := []threadOpenMessage{
				{name: "m", from: "user@s1", to: "builder@s1", kind: format.KindStatus},
				{name: "q", from: "builder@s1", to: "user@s1", kind: format.KindQuestion, refs: []string{"m"}},
			}
			if answered {
				messages = append(messages, threadOpenMessage{name: "a", from: "user@s1", to: "builder@s1", kind: format.KindAnswer, refs: []string{"m", "q"}})
			}
			ids, _ := writeThreadOpenMessages(t, base, messages, func(i int, _ threadOpenMessage) time.Time { return start.Add(time.Duration(i) * 24 * time.Hour) })
			s1 := filepath.Join(base, "s1")
			// The unanswered question is read. The answered one is not, so
			// its only copy that cleanup removes is the one in the outbox.
			moves := [][2]string{{"builder", "m"}, {"user", "q"}}
			if answered {
				moves = [][2]string{{"builder", "m"}, {"builder", "a"}}
			}
			for _, move := range moves {
				if err := os.Rename(filepath.Join(fsq.AgentInboxNew(s1, move[0]), ids[move[1]]+".md"), filepath.Join(fsq.AgentInboxCur(s1, move[0]), ids[move[1]]+".md")); err != nil {
					t.Fatal(err)
				}
			}
			for _, age := range []string{"60h", "1h"} {
				if _, _, err := captureEnvOutput(t, func() error {
					return runCleanup([]string{"--history-older-than", age, "--root", s1, "--yes"})
				}); err != nil {
					t.Fatal(err)
				}
				if age == "60h" {
					if _, err := os.Stat(filepath.Join(fsq.AgentInboxCur(s1, "builder"), ids["m"]+".md")); !os.IsNotExist(err) {
						t.Fatalf("first message after the first cleanup: %v, want removed", err)
					}
				}
			}
			want := 1
			if answered {
				want = 0
				if _, err := os.Stat(filepath.Join(fsq.AgentInboxCur(s1, "builder"), ids["a"]+".md")); err != nil {
					t.Fatalf("answer after the second cleanup: %v, want kept", err)
				}
			}
			if got := runOwnerListJSON(t, base); got.Open != want {
				t.Fatalf("owner list after cleanup = %+v, want %d open", got, want)
			}
		})
	}
}
