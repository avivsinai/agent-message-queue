package thread

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestCollectThread(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("EnsureRootDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatalf("EnsureAgentDirs codex: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
		t.Fatalf("EnsureAgentDirs claude: %v", err)
	}

	now := time.Date(2025, 12, 24, 15, 2, 33, 0, time.UTC)
	msg1 := format.Message{
		Header: format.Header{
			Schema:  1,
			ID:      "msg-1",
			From:    "codex",
			To:      []string{"claude"},
			Thread:  "p2p/claude__codex",
			Subject: "Hello",
			Created: now.Format(time.RFC3339Nano),
		},
		Body: "First",
	}
	msg2 := format.Message{
		Header: format.Header{
			Schema:  1,
			ID:      "msg-2",
			From:    "claude",
			To:      []string{"codex"},
			Thread:  "p2p/claude__codex",
			Subject: "Re: Hello",
			Created: now.Add(2 * time.Second).Format(time.RFC3339Nano),
		},
		Body: "Second",
	}

	data1, err := msg1.Marshal()
	if err != nil {
		t.Fatalf("marshal msg1: %v", err)
	}
	data2, err := msg2.Marshal()
	if err != nil {
		t.Fatalf("marshal msg2: %v", err)
	}

	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatalf("SnapshotDeliveryRoot: %v", err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatalf("OpenDeliveryRoot: %v", err)
	}
	defer func() { _ = deliveryRoot.Close() }()
	if _, err := fsq.DeliverToInbox(deliveryRoot, "claude", "msg-1.md", data1); err != nil {
		t.Fatalf("deliver msg1: %v", err)
	}
	if _, err := fsq.DeliverToInbox(deliveryRoot, "codex", "msg-2.md", data2); err != nil {
		t.Fatalf("deliver msg2: %v", err)
	}

	entries, err := Collect(root, "p2p/claude__codex", []string{"codex", "claude"}, false, nil)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
	if entries[0].ID != "msg-1" || entries[1].ID != "msg-2" {
		t.Fatalf("unexpected order: %v, %v", entries[0].ID, entries[1].ID)
	}
	// The real board sync exhausted its deadline because each export parsed
	// all mailbox bodies. Named hydration must not read unrelated messages.
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, "codex"), "unrelated.md"), []byte("invalid message"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root, "codex"), "msg-1.md"), data1, 0o600); err != nil {
		t.Fatal(err)
	}
	named, err := CollectNamed(root, "p2p/claude__codex", []string{"codex", "claude"}, []string{"msg-2", "msg-1"}, true)
	if err != nil || len(named) != 2 || named[0].Body != "First\n" || named[1].Body != "Second\n" {
		t.Fatalf("named message hydration: %+v, %v", named, err)
	}
}

func TestCollectThreadCorruptMessage(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("EnsureRootDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatalf("EnsureAgentDirs codex: %v", err)
	}

	path := filepath.Join(fsq.AgentInboxNew(root, "codex"), "bad.md")
	if err := os.WriteFile(path, []byte("not a message"), 0o644); err != nil {
		t.Fatalf("write bad message: %v", err)
	}

	if _, err := Collect(root, "p2p/claude__codex", []string{"codex"}, false, nil); err == nil {
		t.Fatalf("expected error for corrupt message")
	}

	called := false
	entries, err := Collect(root, "p2p/claude__codex", []string{"codex"}, false, func(path string, err error) error {
		called = true
		return nil
	})
	if err != nil {
		t.Fatalf("Collect with onError: %v", err)
	}
	if !called {
		t.Fatalf("expected onError to be called")
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 entries, got %d", len(entries))
	}
}

func TestCollectIgnoresDotfilesAndNonMarkdown(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("EnsureRootDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}

	visible := format.Message{
		Header: format.Header{
			Schema:  1,
			ID:      "visible",
			From:    "codex",
			To:      []string{"claude"},
			Thread:  "p2p/claude__codex",
			Created: time.Date(2025, 12, 24, 15, 2, 33, 0, time.UTC).Format(time.RFC3339Nano),
		},
		Body: "visible\n",
	}
	hidden := visible
	hidden.Header.ID = "hidden"
	data, err := visible.Marshal()
	if err != nil {
		t.Fatalf("marshal visible: %v", err)
	}
	hiddenData, err := hidden.Marshal()
	if err != nil {
		t.Fatalf("marshal hidden: %v", err)
	}
	inbox := fsq.AgentInboxNew(root, "codex")
	if err := os.WriteFile(filepath.Join(inbox, "visible.md"), data, 0o600); err != nil {
		t.Fatalf("write visible.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(inbox, ".hidden.md"), hiddenData, 0o600); err != nil {
		t.Fatalf("write .hidden.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(inbox, "notes.txt"), []byte("not a message"), 0o600); err != nil {
		t.Fatalf("write notes.txt: %v", err)
	}

	entries, err := Collect(root, "p2p/claude__codex", []string{"codex"}, false, nil)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(entries) != 1 || entries[0].ID != "visible" {
		t.Fatalf("entries = %#v, want only visible.md", entries)
	}
}

func TestCollectOnErrorNilStillScansLaterMessages(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("EnsureRootDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}

	good := format.Message{
		Header: format.Header{
			Schema:  1,
			ID:      "good",
			From:    "codex",
			To:      []string{"claude"},
			Thread:  "p2p/claude__codex",
			Created: time.Date(2025, 12, 24, 15, 2, 33, 0, time.UTC).Format(time.RFC3339Nano),
		},
		Body: "good\n",
	}
	data, err := good.Marshal()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	inbox := fsq.AgentInboxNew(root, "codex")
	if err := os.WriteFile(filepath.Join(inbox, "a-bad.md"), []byte("not a message"), 0o600); err != nil {
		t.Fatalf("write a-bad.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(inbox, "b-good.md"), data, 0o600); err != nil {
		t.Fatalf("write b-good.md: %v", err)
	}

	entries, err := Collect(root, "p2p/claude__codex", []string{"codex"}, false, func(string, error) error {
		return nil
	})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(entries) != 1 || entries[0].ID != "good" {
		t.Fatalf("entries = %#v, want b-good.md after skipped corrupt file", entries)
	}
}

func TestCollectOnErrorPropagatesCallbackError(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("EnsureRootDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}
	path := filepath.Join(fsq.AgentInboxNew(root, "codex"), "bad.md")
	if err := os.WriteFile(path, []byte("not a message"), 0o600); err != nil {
		t.Fatalf("write bad message: %v", err)
	}

	want := errors.New("stop scan")
	_, err := Collect(root, "p2p/claude__codex", []string{"codex"}, false, func(string, error) error {
		return want
	})
	if !errors.Is(err, want) {
		t.Fatalf("Collect error = %v, want callback error", err)
	}
}

func TestCollectScansNewCurAndOutboxDedupesAndReportsCallbackPath(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("EnsureRootDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatalf("EnsureAgentDirs: %v", err)
	}

	now := time.Date(2025, 12, 24, 15, 2, 33, 0, time.UTC)
	write := func(dir, name, id, body string, created time.Time) {
		t.Helper()
		msg := format.Message{
			Header: format.Header{
				Schema:  1,
				ID:      id,
				From:    "codex",
				To:      []string{"claude"},
				Thread:  "p2p/claude__codex",
				Created: created.Format(time.RFC3339Nano),
			},
			Body: body,
		}
		data, err := msg.Marshal()
		if err != nil {
			t.Fatalf("marshal %s: %v", id, err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	inboxNew := fsq.AgentInboxNew(root, "codex")
	inboxCur := fsq.AgentInboxCur(root, "codex")
	outbox := fsq.AgentOutboxSent(root, "codex")
	write(inboxNew, "from-new.md", "from-new", "new\n", now)
	write(inboxCur, "from-cur.md", "from-cur", "cur\n", now.Add(time.Second))
	write(outbox, "from-sent.md", "from-sent", "sent\n", now.Add(2*time.Second))
	write(outbox, "dup-of-new.md", "from-new", "dup\n", now.Add(3*time.Second))

	corruptPath := filepath.Join(inboxCur, "zz-corrupt.md")
	if err := os.WriteFile(corruptPath, []byte("not a message"), 0o600); err != nil {
		t.Fatalf("write corrupt: %v", err)
	}

	for _, includeBody := range []bool{false, true} {
		t.Run(fmt.Sprintf("includeBody=%v", includeBody), func(t *testing.T) {
			var gotPath string
			var gotErr error
			entries, err := Collect(root, "p2p/claude__codex", []string{"codex"}, includeBody, func(path string, err error) error {
				gotPath = path
				gotErr = err
				return nil
			})
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if gotPath != corruptPath {
				t.Fatalf("onError path = %q, want %q", gotPath, corruptPath)
			}
			if gotErr == nil {
				t.Fatal("onError err is nil, want parse error")
			}
			gotIDs := make([]string, len(entries))
			for i, e := range entries {
				gotIDs[i] = e.ID
				if includeBody && e.Body == "" {
					t.Fatalf("includeBody entry %s has empty body", e.ID)
				}
				if !includeBody && e.Body != "" {
					t.Fatalf("header-only entry %s has body %q", e.ID, e.Body)
				}
			}
			want := []string{"from-new", "from-cur", "from-sent"}
			if len(gotIDs) != 3 || gotIDs[0] != want[0] || gotIDs[1] != want[1] || gotIDs[2] != want[2] {
				t.Fatalf("ids = %v, want %v (duplicate from-new skipped)", gotIDs, want)
			}
		})
	}
}

func TestEntryFromHeaderCarriesContextError(t *testing.T) {
	entry := EntryFromHeader(format.Header{ID: "m1", ContextError: "context.decided"})
	if entry.ContextError != "context.decided" {
		t.Fatalf("ContextError = %q, want context.decided", entry.ContextError)
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"context_error":"context.decided"`) {
		t.Fatalf("entry JSON lost the fact: %s", raw)
	}
}

// The board's history hydrates named entries from the full message file,
// whose map decode folds a repeated key. The one header decoder records
// the fact, so the named entry of a message whose raw context repeats a
// decision key carries context_error; a repeated envelope key outside
// context is not attributed to context.
func TestCollectNamedEntryRecordsDuplicateContextKey(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("EnsureRootDirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatalf("EnsureAgentDirs codex: %v", err)
	}
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	msg := format.Message{
		Header: format.Header{
			Schema: 1, ID: "dup-named", From: "codex", To: []string{"claude"},
			Thread: "p2p/claude__codex", Subject: "decided", Kind: "decision",
			Created: now.Format(time.RFC3339Nano),
			Context: map[string]any{"decision": map[string]any{
				"options": []any{map[string]any{"label": "A"}, map[string]any{"label": "B"}},
				"decided": "A",
			}},
		},
		Body: "recorded",
	}
	data, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	// The message file holds the context as one formatted JSON member;
	// make the raw context repeat "decided" before anything decodes it.
	raw := string(data)
	if !strings.Contains(raw, `"decided": "A"`) {
		t.Fatalf("fixture lacks the decided key: %s", data)
	}
	raw = strings.Replace(raw, `"decided": "A"`, `"decided": "A", "decided": "B"`, 1)
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root, "codex"), "dup-named.md"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := CollectNamed(root, "p2p/claude__codex", []string{"codex"}, []string{"dup-named"}, true)
	if err != nil || len(entries) != 1 {
		t.Fatalf("named entries = %+v, %v", entries, err)
	}
	if entries[0].ContextError != "context.decision.decided" {
		t.Fatalf("context_error = %q, want context.decision.decided", entries[0].ContextError)
	}
	// A repeated envelope key outside context is not attributed to context.
	dupSubject := `{"schema":1,"id":"dup-subject","from":"codex","to":["claude"],"thread":"p2p/claude__codex","kind":"decision","created":"` + now.Format(time.RFC3339Nano) + `","subject":"x","subject":"y","context":{"decision":{"options":[{"label":"A"},{"label":"B"}],"decided":"A"}}}`
	path := filepath.Join(fsq.AgentOutboxSent(root, "codex"), "dup-subject.md")
	if err := os.WriteFile(path, []byte("---json\n"+dupSubject+"\n---\nbody\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries2, err := CollectNamed(root, "p2p/claude__codex", []string{"codex"}, []string{"dup-subject"}, true)
	if err != nil || len(entries2) != 1 {
		t.Fatalf("subject-repeat entries = %+v, %v", entries2, err)
	}
	if entries2[0].ContextError != "" {
		t.Fatalf("context_error = %q, want empty: the repeat is outside context", entries2[0].ContextError)
	}
}

func TestCollectCustomCopiesWithDistinctIDs(t *testing.T) {
	// Gate finding on a3616230: the colliding filename stem was not the ID.
	root := t.TempDir()
	for _, agent := range []string{"alice", "bob"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	for i, agent := range []string{"alice", "bob"} {
		id := "custom-message-one"
		if i == 1 {
			id = "custom-message-two"
		}
		data, err := (format.Message{Header: format.Header{
			Schema: format.CurrentSchema, ID: id, From: "bob", To: []string{agent},
			Thread: "task/custom", Created: "2026-01-01T10:00:00Z",
		}}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(fsq.AgentInboxCur(root, agent), "same-name.md")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := Collect(root, "task/custom", []string{"alice", "bob"}, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].ID != "custom-message-one" || entries[1].ID != "custom-message-two" {
		t.Fatalf("custom IDs collided: %+v", entries)
	}
}

func TestCollectBodyFailureAllowsLaterReadableCopy(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) string {
		t.Helper()
		data, err := (format.Message{Header: format.Header{
			Schema: format.CurrentSchema, ID: "one-readable-id", From: "bob", To: []string{"alice"},
			Thread: "task/one", Created: "2026-01-01T10:00:00Z",
		}, Body: body}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(fsq.AgentInboxCur(root, "alice"), name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	path := write("one.md", "oversized")
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteString(strings.Repeat("x", format.MaxMessageSize))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	write("other.md", "recovered")
	entries, err := Collect(root, "task/one", []string{"alice"}, true, func(string, error) error { return nil })
	if err != nil || len(entries) != 1 || entries[0].Body != "recovered\n" {
		t.Fatalf("body recovery = %+v, %v", entries, err)
	}
}

func withoutOccurrenceVersions(res ScanResult) ScanResult {
	out := res
	out.Entries = make([]Entry, len(res.Entries))
	for i, entry := range res.Entries {
		entry.Occurrences = append([]Occurrence(nil), entry.Occurrences...)
		for j := range entry.Occurrences {
			entry.Occurrences[j].Version = fsq.FileVersion{}
		}
		out.Entries[i] = entry
	}
	return out
}

// Board history (l6dl) already holds immutable listing fields. Only a matching
// mailbox filename can reuse them; the scan still discovers all occurrences.
func TestCollectAllListsKnownCopiesWithoutOpeningThem(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
		t.Fatal(err)
	}
	inbox := fsq.AgentInboxNew(root, "alice")
	id := "2026-01-02T03-04-05.000Z_pid1_abcd1234"
	known := KnownEntry{ID: id, Thread: "work", Created: "2026-01-02T03:04:05Z"}
	write := func(path string, msg KnownEntry) {
		t.Helper()
		data, err := (format.Message{Header: format.Header{ID: msg.ID, Thread: msg.Thread, Created: msg.Created}}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(inbox, id+".md")
	write(path, known)
	write(filepath.Join(fsq.AgentOutboxSent(root, "alice"), id+".md"), known)
	write(filepath.Join(inbox, "old-name.md"), KnownEntry{ID: "fresh", Thread: "work", Created: "2026-01-01T00:00:00Z"})
	roots := []ScanRoot{{Root: root, CountReads: true}}
	want, err := CollectAll(roots, time.Time{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want.HeaderReads != 2 {
		t.Fatalf("HeaderReads without hints = %d, want 2", want.HeaderReads)
	}
	if err := os.WriteFile(path, []byte("unreadable header"), 0o600); err != nil {
		t.Fatal(err)
	}
	hints := map[string]KnownEntry{id: known, "removed": {ID: "removed", Thread: "old"}}
	got, err := CollectAll(roots, time.Time{}, hints, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.HeaderReads != 1 {
		t.Fatalf("HeaderReads with hints = %d, want 1", got.HeaderReads)
	}
	// Regression: PR #3339 (job macos_rest 164632303214) flaked when a file
	// crossed fsq.FileVersionSettle between the two scans. Occurrence.Version
	// and HeaderReads are scan metadata, not part of listing equivalence.
	gotCmp := withoutOccurrenceVersions(got)
	wantCmp := withoutOccurrenceVersions(want)
	gotCmp.HeaderReads = 0
	wantCmp.HeaderReads = 0
	if !reflect.DeepEqual(gotCmp, wantCmp) {
		t.Fatalf("scan with known copies = %+v; want %+v", gotCmp, wantCmp)
	}
}

// Regression (agent-message-queue-idsc5): a concurrent drain moving mail from
// inbox/new to inbox/cur (or removing a file) between listing and reading must
// not fail CollectAll or Collect, while non-ENOENT errors still fail.
func TestCollectHandlesVanishedAndMovedMail(t *testing.T) {
	id := "2027-01-01T18-00-00.000Z_pid1_abcd1234"
	threadID := "work/idsc5"
	rawMsg, err := (format.Message{
		Header: format.Header{
			Schema:  format.CurrentSchema,
			ID:      id,
			From:    "bob",
			To:      []string{"alice"},
			Thread:  threadID,
			Subject: "concurrent drain",
			Created: "2027-01-01T18:00:00Z",
		},
		Body: "hello\n",
	}).Marshal()
	if err != nil {
		t.Fatal(err)
	}

	type testCase struct {
		name           string
		setup          func(t *testing.T, root string)
		mutate         func(t *testing.T, root string)
		wantErr        bool
		wantErrSubstr  string
		wantEntries    int
		wantOccDir     fsq.MailboxLeaf
		wantOccRelPath string
	}

	cases := []testCase{
		{
			name: "moved to cur with another listed copy",
			setup: func(t *testing.T, root string) {
				if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, "alice"), id+".md"), rawMsg, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root, "bob"), id+".md"), rawMsg, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			mutate: func(t *testing.T, root string) {
				if err := os.Rename(
					filepath.Join(fsq.AgentInboxNew(root, "alice"), id+".md"),
					filepath.Join(fsq.AgentInboxCur(root, "alice"), id+".md"),
				); err != nil {
					t.Fatal(err)
				}
			},
			wantEntries:    1,
			wantOccDir:     fsq.MailboxOutboxSent,
			wantOccRelPath: filepath.Join("agents", "bob", "outbox", "sent", id+".md"),
		},
		{
			name: "moved to cur without another listed copy",
			setup: func(t *testing.T, root string) {
				if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, "alice"), id+".md"), rawMsg, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			mutate: func(t *testing.T, root string) {
				if err := os.Rename(
					filepath.Join(fsq.AgentInboxNew(root, "alice"), id+".md"),
					filepath.Join(fsq.AgentInboxCur(root, "alice"), id+".md"),
				); err != nil {
					t.Fatal(err)
				}
			},
			wantEntries:    1,
			wantOccDir:     fsq.MailboxInboxCur,
			wantOccRelPath: filepath.Join("agents", "alice", "inbox", "cur", id+".md"),
		},
		{
			name: "removed from inbox/new completely",
			setup: func(t *testing.T, root string) {
				if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, "alice"), id+".md"), rawMsg, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			mutate: func(t *testing.T, root string) {
				if err := os.Remove(filepath.Join(fsq.AgentInboxNew(root, "alice"), id+".md")); err != nil {
					t.Fatal(err)
				}
			},
			wantEntries: 0,
		},
		{
			name: "removed from inbox/cur completely",
			setup: func(t *testing.T, root string) {
				if err := os.WriteFile(filepath.Join(fsq.AgentInboxCur(root, "alice"), id+".md"), rawMsg, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			mutate: func(t *testing.T, root string) {
				if err := os.Remove(filepath.Join(fsq.AgentInboxCur(root, "alice"), id+".md")); err != nil {
					t.Fatal(err)
				}
			},
			wantEntries: 0,
		},
		{
			name: "non-ENOENT error still fails",
			setup: func(t *testing.T, root string) {
				if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, "alice"), id+".md"), rawMsg, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			mutate: func(t *testing.T, root string) {
				if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, "alice"), id+".md"), []byte("corrupt message"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantErr:       true,
			wantErrSubstr: filepath.Join("inbox", "new", id+".md"),
		},
		{
			name: "moved to cur with corrupt cur copy still fails",
			setup: func(t *testing.T, root string) {
				if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, "alice"), id+".md"), rawMsg, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			mutate: func(t *testing.T, root string) {
				if err := os.Remove(filepath.Join(fsq.AgentInboxNew(root, "alice"), id+".md")); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(fsq.AgentInboxCur(root, "alice"), id+".md"), []byte("corrupt cur"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantErr:       true,
			wantErrSubstr: filepath.Join("inbox", "cur", id+".md"),
		},
	}

	makeRoot := func(t *testing.T, setup func(*testing.T, string)) string {
		t.Helper()
		root := t.TempDir()
		for _, agent := range []string{"alice", "bob"} {
			if err := fsq.EnsureAgentDirs(root, agent); err != nil {
				t.Fatal(err)
			}
		}
		setup(t, root)
		return root
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("CollectAll", func(t *testing.T) {
				root := makeRoot(t, tc.setup)
				listed, err := listAll([]ScanRoot{{Root: root, Agents: []string{"alice", "bob"}}}, time.Time{}, nil)
				if err != nil {
					t.Fatalf("listAll: %v", err)
				}
				tc.mutate(t, root)
				var errorPaths []string
				onErr := func(path string, err error) error {
					errorPaths = append(errorPaths, path)
					return nil
				}
				if tc.wantErr {
					onErr = nil
				}
				got, err := readAll(listed, nil, nil, onErr)
				if tc.wantErr {
					if err == nil {
						t.Fatalf("readAll succeeded, want error containing %q", tc.wantErrSubstr)
					}
					if !strings.Contains(err.Error(), tc.wantErrSubstr) {
						t.Fatalf("readAll error = %v, want substring %q", err, tc.wantErrSubstr)
					}
					return
				}
				if err != nil {
					t.Fatalf("readAll: %v", err)
				}
				if len(errorPaths) != 0 {
					t.Fatalf("unexpected onError calls: %v", errorPaths)
				}
				if len(got.Entries) != tc.wantEntries {
					t.Fatalf("entries = %+v, want %d", got.Entries, tc.wantEntries)
				}
				if tc.wantEntries == 1 {
					entry := got.Entries[0]
					if entry.ID != id {
						t.Fatalf("entry ID = %q, want %q", entry.ID, id)
					}
					wantPath := filepath.Join(root, tc.wantOccRelPath)
					if len(entry.Occurrences) != 1 || entry.Occurrences[0].Dir != tc.wantOccDir || entry.Occurrences[0].Path != wantPath {
						t.Fatalf("occurrences = %+v, want single %s at %s", entry.Occurrences, tc.wantOccDir, wantPath)
					}
				}
			})

			t.Run("Collect", func(t *testing.T) {
				root := makeRoot(t, tc.setup)
				listed, err := listCollect(root, []string{"alice", "bob"})
				if err != nil {
					t.Fatalf("listCollect: %v", err)
				}
				tc.mutate(t, root)
				var errorPaths []string
				onErr := func(path string, err error) error {
					errorPaths = append(errorPaths, path)
					return nil
				}
				if tc.wantErr {
					onErr = nil
				}
				got, err := readCollect(listed, threadID, true, onErr)
				if tc.wantErr {
					if err == nil {
						t.Fatalf("readCollect succeeded, want error containing %q", tc.wantErrSubstr)
					}
					if !strings.Contains(err.Error(), tc.wantErrSubstr) {
						t.Fatalf("readCollect error = %v, want substring %q", err, tc.wantErrSubstr)
					}
					return
				}
				if err != nil {
					t.Fatalf("readCollect: %v", err)
				}
				if len(errorPaths) != 0 {
					t.Fatalf("unexpected onError calls: %v", errorPaths)
				}
				if len(got) != tc.wantEntries {
					t.Fatalf("entries = %+v, want %d", got, tc.wantEntries)
				}
				if tc.wantEntries == 1 {
					if got[0].ID != id || got[0].Body != "hello\n" {
						t.Fatalf("entry = %+v, want ID %q and body %q", got[0], id, "hello\n")
					}
				}
			})
		})
	}
}
