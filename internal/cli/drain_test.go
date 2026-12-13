package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/receipt"
)

func TestRunDrainMovesToCur(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("EnsureRootDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "bob"); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}

	// Create a message
	msg := format.Message{
		Header: format.Header{
			Schema:  1,
			ID:      "test-msg-1",
			From:    "bob",
			To:      []string{"alice"},
			Thread:  "p2p/alice__bob",
			Subject: "Test message",
			Created: "2025-12-24T10:00:00Z",
		},
		Body: "Hello Alice!",
	}
	data, err := msg.Marshal()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := deliverToInboxForTest(t, root, "alice", "test-msg-1.md", data); err != nil {
		t.Fatalf("deliver: %v", err)
	}

	// Verify message is in new
	newPath := filepath.Join(fsq.AgentInboxNew(root, "alice"), "test-msg-1.md")
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("message should be in new: %v", err)
	}

	// Drain
	result := runDrainJSON(t, root, "alice", 0, false)
	if result.Count != 1 {
		t.Fatalf("expected count 1, got %d", result.Count)
	}
	if result.Drained[0].ID != "test-msg-1" {
		t.Errorf("expected ID test-msg-1, got %s", result.Drained[0].ID)
	}
	if !result.Drained[0].MovedToCur {
		t.Errorf("expected MovedToCur=true")
	}

	// Verify message moved to cur
	curPath := filepath.Join(fsq.AgentInboxCur(root, "alice"), "test-msg-1.md")
	if _, err := os.Stat(curPath); err != nil {
		t.Errorf("message should be in cur: %v", err)
	}
	if _, err := os.Stat(newPath); !os.IsNotExist(err) {
		t.Errorf("message should NOT be in new anymore")
	}

	receipts, err := receipt.List(root, "alice", receipt.ListFilter{
		MsgID: "test-msg-1",
		Stage: receipt.StageDrained,
	})
	if err != nil {
		t.Fatalf("receipt.List: %v", err)
	}
	if len(receipts) != 1 {
		t.Fatalf("expected 1 drained receipt, got %d", len(receipts))
	}
	if receipts[0].Sender != "bob" || receipts[0].Consumer != "alice" {
		t.Errorf("unexpected drained receipt: %+v", receipts[0])
	}

	// Second drain should return empty
	result2 := runDrainJSON(t, root, "alice", 0, false)
	if result2.Count != 0 {
		t.Errorf("second drain should be empty, got %d", result2.Count)
	}
}

// A drain that names another handle than the shell's pin still drains, and
// says on stderr which handle it acts as.
func TestRunDrainAsAnotherHandleNamesThePinnedHandle(t *testing.T) {
	root := t.TempDir()
	for _, handle := range []string{"alice", "bob"} {
		if err := fsq.EnsureAgentDirs(root, handle); err != nil {
			t.Fatalf("EnsureAgentDirs %s: %v", handle, err)
		}
	}
	msg := format.Message{
		Header: format.Header{
			Schema: 1, ID: "msg-bob-1", From: "alice", To: []string{"bob"},
			Thread: "p2p/alice__bob", Subject: "for bob", Created: "2025-12-24T10:00:00Z",
		},
		Body: "hello bob",
	}
	data, err := msg.Marshal()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := deliverToInboxForTest(t, root, "bob", "msg-bob-1.md", data); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	t.Setenv(envRoot, root)
	t.Setenv(envMe, "alice")

	stdout, stderr, err := captureEnvOutput(t, func() error {
		return runDrain([]string{"--me", "bob", "--json"})
	})
	if err != nil {
		t.Fatalf("runDrain: %v", err)
	}
	var result drainResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("unmarshal: %v (stdout: %s)", err, stdout)
	}
	if result.Count != 1 || result.Drained[0].ID != "msg-bob-1" {
		t.Fatalf("drain result = %+v, want msg-bob-1 drained", result)
	}
	if _, err := os.Stat(filepath.Join(fsq.AgentInboxCur(root, "bob"), "msg-bob-1.md")); err != nil {
		t.Fatalf("message not in bob's cur: %v", err)
	}
	want := "amq: this shell is alice (AM_ME), and this command acts as bob (--me); it does not read or send mail for alice\n"
	if stderr != want {
		t.Fatalf("stderr = %q, want %q", stderr, want)
	}
}

func TestRunDrainWithBody(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("EnsureRootDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "bob"); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}

	msg := format.Message{
		Header: format.Header{
			Schema:  1,
			ID:      "body-test",
			From:    "bob",
			To:      []string{"alice"},
			Thread:  "p2p/alice__bob",
			Subject: "With body",
			Created: "2025-12-24T11:00:00Z",
		},
		Body: "This is the message body.",
	}
	data, _ := msg.Marshal()
	if _, err := deliverToInboxForTest(t, root, "alice", "body-test.md", data); err != nil {
		t.Fatalf("deliver: %v", err)
	}

	t.Run("without include-body", func(t *testing.T) {
		// Need to re-create since previous test moved it
		root := t.TempDir()
		if err := fsq.EnsureRootDirs(root); err != nil {
			t.Fatal(err)
		}
		if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
			t.Fatal(err)
		}
		if err := fsq.EnsureAgentDirs(root, "bob"); err != nil {
			t.Fatal(err)
		}
		if _, err := deliverToInboxForTest(t, root, "alice", "body-test.md", data); err != nil {
			t.Fatal(err)
		}

		result := runDrainJSON(t, root, "alice", 0, false)
		if result.Drained[0].Body != "" {
			t.Errorf("expected empty body, got %q", result.Drained[0].Body)
		}
	})

	t.Run("with include-body", func(t *testing.T) {
		root := t.TempDir()
		if err := fsq.EnsureRootDirs(root); err != nil {
			t.Fatal(err)
		}
		if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
			t.Fatal(err)
		}
		if err := fsq.EnsureAgentDirs(root, "bob"); err != nil {
			t.Fatal(err)
		}
		if _, err := deliverToInboxForTest(t, root, "alice", "body-test.md", data); err != nil {
			t.Fatal(err)
		}

		result := runDrainJSON(t, root, "alice", 0, true)
		if result.Drained[0].Body != "This is the message body.\n" {
			t.Errorf("expected body, got %q", result.Drained[0].Body)
		}
	})
}

func TestDrainShowsHowToCloseTodo(t *testing.T) {
	root := initFollowUpRootForTest(t)
	todo := format.Header{From: "alice", To: []string{"bob"}, Thread: "work", Kind: format.KindTodo}
	deliverOriginalForReply(t, root, "bob", todo)
	out, err := captureStdout(t, func() error {
		return runDrain([]string{"--root", root, "--me", "bob", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Drained []struct {
			Completion threadOpenRecipe `json:"completion"`
		} `json:"drained"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil || len(result.Drained) != 1 {
		t.Fatalf("unexpected drain JSON %q: %v", out, err)
	}
	if got := result.Drained[0].Completion; got.Kind != "status" || !slices.Equal(got.Labels, []string{"done"}) {
		t.Fatalf("todo completion = %+v, want status with done label", got)
	}

	id := deliverOriginalForReply(t, root, "bob", todo)
	out, err = captureStdout(t, func() error {
		return runDrain([]string{"--root", root, "--me", "bob", "--include-body"})
	})
	if err != nil {
		t.Fatal(err)
	}
	line := ""
	for _, candidate := range strings.Split(string(out), "\n") {
		if strings.Contains(candidate, "Close with: amq reply") {
			line = candidate
			break
		}
	}
	fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(line), "Close with:"))
	if len(fields) < 2 {
		t.Fatalf("drain output has no close recipe: %q", out)
	}
	args := append([]string{"--root", root, "--me", "bob"}, fields[2:]...)
	for i := range args {
		if args[i] == "@<file>" {
			args[i] = "done"
		}
	}
	if err := runReply(args); err != nil {
		t.Fatalf("run printed close recipe: %v", err)
	}
	entries, err := os.ReadDir(fsq.AgentInboxNew(root, "alice"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("close recipe delivered %d replies, %v", len(entries), err)
	}
	reply, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "alice"), entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if !wakeEligible(reply.Header) {
		t.Fatalf("printed close recipe is passive: notify=%q", reply.Header.Notify)
	}
	want := "  Close with: amq reply --id " + id + " --kind status --labels done --notify wake --body @<file>"
	if !slices.Contains(strings.Split(string(out), "\n"), want) {
		t.Fatalf("drain output %q is missing %q", out, want)
	}
}

func TestRunDrainLimit(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("EnsureRootDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "bob"); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}

	// Create 5 messages
	for i := 0; i < 5; i++ {
		msg := format.Message{
			Header: format.Header{
				Schema:  1,
				ID:      "msg-" + string(rune('a'+i)),
				From:    "bob",
				To:      []string{"alice"},
				Thread:  "p2p/alice__bob",
				Subject: "Test " + string(rune('A'+i)),
				Created: "2025-12-24T10:00:0" + string(rune('0'+i)) + "Z",
			},
			Body: "body",
		}
		data, _ := msg.Marshal()
		if _, err := deliverToInboxForTest(t, root, "alice", "msg-"+string(rune('a'+i))+".md", data); err != nil {
			t.Fatalf("deliver msg %d: %v", i, err)
		}
	}

	// Drain with limit 2
	result := runDrainJSON(t, root, "alice", 2, false)
	if result.Count != 2 {
		t.Errorf("expected count 2, got %d", result.Count)
	}

	// Verify only 2 moved to cur
	curEntries, _ := os.ReadDir(fsq.AgentInboxCur(root, "alice"))
	if len(curEntries) != 2 {
		t.Errorf("expected 2 in cur, got %d", len(curEntries))
	}

	// Verify 3 still in new
	newEntries, _ := os.ReadDir(fsq.AgentInboxNew(root, "alice"))
	if len(newEntries) != 3 {
		t.Errorf("expected 3 in new, got %d", len(newEntries))
	}
}

func TestDrainInboxItemsConcurrentClaimsSingleWinner(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("EnsureRootDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "bob"); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}

	msg := format.Message{
		Header: format.Header{
			Schema:  format.CurrentSchema,
			ID:      "claim-once",
			From:    "bob",
			To:      []string{"alice"},
			Thread:  "p2p/alice__bob",
			Subject: "Claim once",
			Created: "2025-12-24T10:00:00Z",
		},
		Body: "Only one drain may consume this.",
	}
	data, err := msg.Marshal()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := deliverToInboxForTest(t, root, "alice", "claim-once.md", data); err != nil {
		t.Fatalf("deliver: %v", err)
	}

	const workers = 2
	deliveryRoot := openDeliveryRootForCLITest(t, root)
	start := make(chan struct{})
	results := make(chan []inboxItem, workers)
	errs := make(chan error, workers)

	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			<-start
			items, err := drainInboxItems(deliveryRoot, root, "alice", false, 0, &headerValidator{})
			if err != nil {
				errs <- err
				return
			}
			results <- items
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)

	for err := range errs {
		t.Fatalf("drainInboxItems: %v", err)
	}

	total := 0
	for items := range results {
		total += len(items)
		for _, item := range items {
			if item.ID != "claim-once" {
				t.Fatalf("unexpected drained item: %+v", item)
			}
			if !item.MovedToCur || item.MovedToDLQ {
				t.Fatalf("expected a single cur claim, got %+v", item)
			}
		}
	}
	if total != 1 {
		t.Fatalf("expected exactly one drained item across concurrent drains, got %d", total)
	}

	receipts, err := receipt.List(root, "alice", receipt.ListFilter{
		MsgID: "claim-once",
		Stage: receipt.StageDrained,
	})
	if err != nil {
		t.Fatalf("receipt.List: %v", err)
	}
	if len(receipts) != 1 {
		t.Fatalf("expected exactly one drained receipt, got %d", len(receipts))
	}
}

func TestDrainInboxItemsReturnsClaimedResultsWithLaterPostClaimError(t *testing.T) {
	root := initializedSendMailboxRoot(t, "alice", "bob")
	deliverGuardMessage(t, root, "alice", "a-complete")
	deliverGuardMessage(t, root, "alice", "b-interrupted")
	injectedErr := errors.New("injected post-claim failure")

	items, err := drainInboxItemsWithClaimHook(
		openDeliveryRootForCLITest(t, root),
		root,
		"alice",
		true,
		0,
		&headerValidator{},
		true,
		func(claimed string) error {
			if claimed == "b-interrupted.md" {
				return injectedErr
			}
			return nil
		},
	)
	if !errors.Is(err, injectedErr) {
		t.Fatalf("drain error = %v, want injected post-claim failure", err)
	}
	if len(items) != 2 {
		t.Fatalf("returned items = %d, want both committed claims: %#v", len(items), items)
	}
	itemsByID := make(map[string]inboxItem, len(items))
	for _, item := range items {
		itemsByID[item.ID] = item
	}
	if item := itemsByID["a-complete"]; item.ID != "a-complete" || !item.MovedToCur || item.ParseError != "" {
		t.Fatalf("completed first claim was hidden or changed: %#v", item)
	}
	if item := itemsByID["b-interrupted"]; item.ID != "b-interrupted" ||
		item.ParseError == "" ||
		item.FailureReason != "processing_error" ||
		item.MovedToCur ||
		item.MovedToDLQ {
		t.Fatalf("interrupted committed claim was not surfaced: %#v", item)
	}
}

func TestRunDrainCorruptMessage(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("EnsureRootDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}

	// Write a corrupt message directly
	newDir := fsq.AgentInboxNew(root, "alice")
	corruptPath := filepath.Join(newDir, "corrupt.md")
	if err := os.WriteFile(corruptPath, []byte("not valid frontmatter"), 0o600); err != nil {
		t.Fatalf("write corrupt: %v", err)
	}

	result := runDrainJSON(t, root, "alice", 0, false)
	if result.Count != 1 {
		t.Fatalf("expected count 1, got %d", result.Count)
	}
	if result.Drained[0].ParseError == "" {
		t.Errorf("expected parse error for corrupt message")
	}
	if !result.Drained[0].MovedToDLQ {
		t.Errorf("corrupt message should be moved to DLQ")
	}

	// Verify corrupt message moved to DLQ (not cur)
	curPath := filepath.Join(fsq.AgentInboxCur(root, "alice"), "corrupt.md")
	if _, err := os.Stat(curPath); err == nil {
		t.Errorf("corrupt message should NOT be in cur (should be in DLQ)")
	}

	// Verify message is in DLQ
	dlqNewDir := fsq.AgentDLQNew(root, "alice")
	entries, err := os.ReadDir(dlqNewDir)
	if err != nil {
		t.Fatalf("read DLQ dir: %v", err)
	}
	if len(entries) != 1 {
		t.Errorf("expected 1 DLQ message, got %d", len(entries))
	}

	receipts, err := receipt.List(root, "alice", receipt.ListFilter{
		MsgID: "corrupt",
		Stage: receipt.StageDLQ,
	})
	if err != nil {
		t.Fatalf("receipt.List: %v", err)
	}
	if len(receipts) != 1 {
		t.Fatalf("expected 1 dlq receipt, got %d", len(receipts))
	}
	if receipts[0].Detail == "" {
		t.Errorf("expected dlq receipt detail to be populated")
	}
}

// Regression: bead agent-message-queue-envj. Bridge writes keep their peer-qualified sender in the drained receipt without a normalization warning; local receipts keep today's bytes.
func TestRunDrainRecordsSender(t *testing.T) {
	for _, tc := range []struct {
		name      string
		from      string
		want      string
		wantBytes bool
	}{
		{name: "local", from: "bob", want: "bob", wantBytes: true},
		{name: "bridge_peer", from: "  host-a/sender  ", want: "host-a/sender"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
				t.Fatal(err)
			}
			data, err := (format.Message{
				Header: format.Header{
					Schema:  format.CurrentSchema,
					ID:      "receipt-sender",
					From:    tc.from,
					To:      []string{"alice"},
					Thread:  "acceptance-194-cross-host",
					Created: "2026-12-01T14:25:00Z",
				},
				Body: "Cross-host acceptance on installed 0.194.0.",
			}).Marshal()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := deliverToInboxForTest(t, root, "alice", "receipt-sender.md", data); err != nil {
				t.Fatal(err)
			}
			_, stderr := captureOutput(t, func() error {
				result := runDrainJSON(t, root, "alice", 0, false)
				if result.Count != 1 {
					t.Fatalf("drained count = %d, want 1", result.Count)
				}
				return nil
			})
			if stderr != "" {
				t.Fatalf("stderr = %q, want no normalization warning", stderr)
			}
			records, err := receipt.List(root, "alice", receipt.ListFilter{MsgID: "receipt-sender", Stage: receipt.StageDrained})
			if err != nil {
				t.Fatal(err)
			}
			if len(records) != 1 || records[0].Sender != tc.want {
				t.Fatalf("drained receipts = %#v, want one sender %q", records, tc.want)
			}
			if tc.wantBytes {
				raw, err := records[0].Marshal()
				if err != nil {
					t.Fatal(err)
				}
				want := []byte("{\n  \"schema\": 1,\n  \"msg_id\": \"receipt-sender\",\n  \"thread\": \"acceptance-194-cross-host\",\n  \"sender\": \"bob\",\n  \"consumer\": \"alice\",\n  \"stage\": \"drained\",\n  \"emitted_at\": \"" + records[0].EmittedAt + "\"\n}\n")
				if !bytes.Equal(raw, want) {
					t.Fatalf("local receipt bytes = %s, want %s", raw, want)
				}
			}
		})
	}
}

func runDrainCapture(t *testing.T, args []string) string {
	t.Helper()
	output, err := captureEnvStdout(t, func() error { return runDrain(args) })
	if err != nil {
		t.Fatalf("runDrain: %v", err)
	}
	return output
}

func runDrainJSON(t *testing.T, root, agent string, limit int, includeBody bool) drainResult {
	t.Helper()
	args := []string{"--root", root, "--me", agent, "--json"}
	if limit > 0 {
		args = append(args, "--limit", strconv.Itoa(limit))
	}
	if includeBody {
		args = append(args, "--include-body")
	}
	output, err := captureEnvStdout(t, func() error { return runDrain(args) })
	if err != nil {
		t.Fatalf("runDrain: %v", err)
	}

	var result drainResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("unmarshal: %v (output: %s)", err, output)
	}
	return result
}

// A sandbox that grants write access only to <root>/agents/<me>/ relies on
// drain writing nothing else, as `amq drain --help` documents.
func TestRunDrainWritesOnlyItsDocumentedSet(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"alice", "bob"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	msg := format.Message{Header: format.Header{Schema: 1, ID: "good", From: "bob", To: []string{"alice"}, Thread: "p2p/alice__bob", Subject: "Hi", Created: "2025-12-24T10:00:00Z"}, Body: "Hello"}
	data, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deliverToInboxForTest(t, root, "alice", "good.md", data); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, "alice"), "corrupt.md"), []byte("not valid frontmatter"), 0o600); err != nil {
		t.Fatal(err)
	}
	type stamp struct {
		mod  time.Time
		size int64
	}
	snapshot := func() map[string]stamp {
		out := map[string]stamp{}
		if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			out[filepath.ToSlash(rel)] = stamp{info.ModTime(), info.Size()}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	allowed := func(rel string) bool {
		if rel == "agents/alice" {
			return true // the parent of presence.json and .presence.lock
		}
		for _, p := range []string{"inbox/tmp", "inbox/new", "inbox/cur", "receipts", "receipts-pending", "dlq/tmp", "dlq/new", "follow-ups", ".presence.lock", "presence.json"} {
			p = "agents/alice/" + p
			if rel == p || strings.HasPrefix(rel, p+"/") {
				return true
			}
		}
		return false
	}
	// A write in the same clock tick as the setup must still change a time.
	time.Sleep(10 * time.Millisecond)
	before := snapshot()

	if result := runDrainJSON(t, root, "alice", 0, false); result.Count != 2 {
		t.Fatalf("drained %d messages, want 2", result.Count)
	}
	after := snapshot()
	for rel, s := range after {
		if old, ok := before[rel]; (!ok || old != s) && !allowed(rel) {
			t.Errorf("drain wrote %s outside its documented set", rel)
		}
	}
	for rel := range before {
		if _, ok := after[rel]; !ok && !allowed(rel) {
			t.Errorf("drain removed %s outside its documented set", rel)
		}
	}
}

// A sandbox that grants write access to exactly `<root>/agents` (the fixed
// token a Codex seat can pin as sandbox_workspace_write.writable_roots)
// relies on `amq send` and `amq reply` writing only under the mailbox
// root: the recipient's inbox, the sender's outbox, and the receipts /
// presence dirs of both.
func TestRunSendAndReplyWriteOnlyUnderAgents(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"alice", "qa"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	configureSendTestRoot(t, root, "alice", "qa")

	type stamp struct {
		mod  time.Time
		size int64
	}
	snapshot := func() map[string]stamp {
		out := map[string]stamp{}
		if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			out[filepath.ToSlash(rel)] = stamp{info.ModTime(), info.Size()}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	isWritableInsideAgents := func(rel string) bool {
		return strings.HasPrefix(rel, "agents/")
	}

	before := snapshot()
	if err := runSend([]string{
		"--root", root, "--me", "alice", "--to", "qa",
		"--subject", "probe", "--body", "needle",
	}); err != nil {
		t.Fatal(err)
	}
	after := snapshot()
	for rel, info := range after {
		if old, ok := before[rel]; (!ok || old != info) && !isWritableInsideAgents(rel) {
			t.Errorf("amq send changed %q outside agents/", rel)
		}
	}

	// Now reply as qa -> alice, and check again.
	// The --id of the just-received message: sole file in qa's inbox/new.
	names, err := os.ReadDir(fsq.AgentInboxNew(root, "qa"))
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 {
		t.Fatalf("qa/inbox/new holds %d files, want 1", len(names))
	}
	id := strings.TrimSuffix(names[0].Name(), ".md")
	if err := runReply([]string{
		"--root", root, "--me", "qa", "--id", id,
		"--body", "answer",
	}); err != nil {
		t.Fatal(err)
	}
	after = snapshot()
	for rel, info := range after {
		if old, ok := before[rel]; (!ok || old != info) && !isWritableInsideAgents(rel) {
			t.Errorf("amq reply changed %q outside agents/", rel)
		}
	}
}

// The fact travels with the message where it is read: a message whose raw
// context repeats a key prints one "Context is not valid" line on drain
// and carries context_error in its JSON; a clean message prints nothing.
func TestDrainShowsContextError(t *testing.T) {
	root := t.TempDir()
	for _, agent := range []string{"alice", "bob"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatalf("EnsureAgentDirs: %v", err)
		}
	}
	// The raw file's context repeats "label".
	file := `---json
{
  "schema": 1,
  "id": "dup-ctx",
  "from": "bob",
  "to": ["alice"],
  "thread": "p2p/alice__bob",
  "subject": "decided",
  "kind": "decision",
  "created": "2025-12-24T11:00:00Z",
  "context": {"decision": {"options": [{"label": "On", "label": "Off"}]}}
}
---
recorded
`
	if _, err := deliverToInboxForTest(t, root, "alice", "dup-ctx.md", []byte(file)); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	// Text face.
	text := runDrainCapture(t, []string{"--root", root, "--me", "alice", "--include-body"})
	if !strings.Contains(text, "Context is not valid: it repeats the key context.decision.options.label.") {
		t.Fatalf("drain text lacks the context-error line:\n%s", text)
	}
	// JSON face: redeliver, the text drain claimed the file into cur.
	if _, err := deliverToInboxForTest(t, root, "alice", "dup-ctx2.md", []byte(strings.Replace(file, `"id": "dup-ctx"`, `"id": "dup-ctx2"`, 1))); err != nil {
		t.Fatalf("deliver 2: %v", err)
	}
	result := runDrainJSON(t, root, "alice", 0, true)
	if len(result.Drained) != 1 || result.Drained[0].ContextError != "context.decision.options.label" {
		t.Fatalf("drain json context_error = %+v", result.Drained)
	}
}
