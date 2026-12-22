package collect_test

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage"
	collect "github.com/avivsinai/agent-message-queue/usage/collect"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// Observed defect: a six-hour clock rollback left the latest attempt in the
// future, so historyDue suppressed every new pass until the clock caught up.
func TestHistoryCollectsAfterClockRollback(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "pi")
	path := filepath.Join(home, "agent", "sessions", "demo", "one.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	content := `{"type":"session","version":3,"id":"pi-session","cwd":"/work/demo"}` + "\n" +
		`{"type":"message","id":"one","timestamp":"2026-12-08T10:00:00Z","message":{"role":"assistant","model":"model","usage":{"input":1,"output":1}}}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := usagecache.New(filepath.Join(dir, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	history, _ := store.History()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	fx := edge.Effects{Clock: func() time.Time { return now }, Store: store, History: boardusage.NewHistoryDecoder()}
	req := collect.Request{Interval: time.Hour, Deadline: time.Second,
		History: collect.History{Homes: map[string][]string{"pi": {home}}, Bytes: 1 << 20, Deadline: time.Second}}
	collect.Run(context.Background(), req, fx)
	journal, err := history.LoadJournal()
	if err != nil || len(journal.Attempts) != 1 {
		t.Fatalf("initial history attempt = %+v, err=%v", journal.Attempts, err)
	}
	journal.Attempts[0].ReservedAt = now.Add(6 * time.Hour)
	journal.Attempts[0].DeadlineAt = journal.Attempts[0].ReservedAt.Add(time.Second)
	journal.Attempts[0].StartedAt = usage.Some(journal.Attempts[0].ReservedAt)
	journal.Attempts[0].FinishedAt = usage.Some(journal.Attempts[0].ReservedAt)
	if err := history.SaveJournal(journal); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(strings.Replace(strings.SplitAfterN(content, "\n", 2)[1], "one", "two", 1)); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	collect.Run(context.Background(), req, fx)
	record, found, err := history.LoadRecord(path)
	if err != nil || !found || len(record.Rows) != 2 {
		t.Fatalf("clock rollback suppressed new transcript: rows=%d found=%t err=%v", len(record.Rows), found, err)
	}
}

// Observed defect: an expiring wall deadline made every pass stop during
// discovery and before indexing any file, save More, and re-run the same
// incomplete scan forever, logging "N transcript reads could not finish"
// each time. The scan must make forward progress on every pass and converge.
func TestHistoryExpiredDeadlineMakesProgress(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "pi")
	content := `{"type":"session","version":3,"id":"pi-session","cwd":"/work/demo"}` + "\n" +
		`{"type":"message","id":"one","timestamp":"2026-12-08T10:00:00Z","message":{"role":"assistant","model":"model","usage":{"input":1,"output":1}}}` + "\n"
	for i := 0; i < 3; i++ {
		path := filepath.Join(home, "agent", "sessions", "demo", string(rune('a'+i))+".jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := usagecache.New(filepath.Join(dir, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	history, _ := store.History()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	fx := edge.Effects{Clock: func() time.Time { return now }, Store: store, History: boardusage.NewHistoryDecoder()}
	// A nanosecond wall deadline expires immediately, reproducing the live
	// repeated-incomplete-scan loop.
	req := collect.Request{Interval: time.Minute, Deadline: time.Second,
		History: collect.History{Homes: map[string][]string{"pi": {home}}, Bytes: 1 << 20, Deadline: time.Nanosecond}}
	for pass := 0; pass < 12; pass++ {
		now = now.Add(5 * time.Second)
		collect.Run(context.Background(), req, fx)
	}
	index, err := history.LoadIndex()
	if err != nil {
		t.Fatal(err)
	}
	if len(index.Files) != 3 {
		t.Fatalf("scan did not converge: files=%d, want 3", len(index.Files))
	}
	// Every cursor must reach its transcript's actual size and More must
	// settle; a stalled cursor or a stuck More is the live loop.
	for path, file := range index.Files {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if file.Cursor.Offset != info.Size() {
			t.Errorf("cursor stalled: %s offset=%d size=%d", filepath.Base(path), file.Cursor.Offset, info.Size())
		}
	}
	if index.More {
		t.Errorf("More never settled after convergence")
	}
	// The persisted usage row must be readable, not just the cursor advanced.
	for path := range index.Files {
		record, found, err := history.LoadRecord(path)
		if err != nil || !found {
			t.Fatalf("usage record unreadable for %s: found=%t err=%v", filepath.Base(path), found, err)
		}
		if len(record.Rows) == 0 {
			t.Errorf("no usage rows persisted for %s", filepath.Base(path))
		}
	}

	// After convergence a transcript may grow. Appending a usage row must
	// resume the settled file, persist the new row, and settle More again.
	grew := filepath.Join(home, "agent", "sessions", "demo", "a.jsonl")
	appendLine := strings.SplitAfterN(content, "\n", 2)[1]
	f, err := os.OpenFile(grew, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(strings.Replace(appendLine, "one", "two", 1)); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 5; pass++ {
		now = now.Add(2 * time.Minute)
		collect.Run(context.Background(), req, fx)
	}
	index, err = history.LoadIndex()
	if err != nil {
		t.Fatal(err)
	}
	for path, file := range index.Files {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if file.Cursor.Offset != info.Size() {
			t.Errorf("cursor stalled after append: %s offset=%d size=%d", filepath.Base(path), file.Cursor.Offset, info.Size())
		}
	}
	if index.More {
		t.Errorf("More never settled after appended row was read")
	}

	// Truncating a transcript to its session header invalidates the cached
	// cursor: the next passes must rebuild it to the truncated size, settle
	// More, and drop the stale usage rows.
	header := strings.SplitAfterN(content, "\n", 2)[0]
	if err := os.WriteFile(grew, []byte(header), 0o600); err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 5; pass++ {
		now = now.Add(2 * time.Minute)
		collect.Run(context.Background(), req, fx)
	}
	index, err = history.LoadIndex()
	if err != nil {
		t.Fatal(err)
	}
	resolvedGrew, err := filepath.EvalSymlinks(grew)
	if err != nil {
		t.Fatal(err)
	}
	for path, file := range index.Files {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if file.Cursor.Offset != info.Size() {
			t.Errorf("cursor stalled after truncation: %s offset=%d size=%d", filepath.Base(path), file.Cursor.Offset, info.Size())
		}
	}
	if index.More {
		t.Errorf("More never settled after truncation")
	}
	record, found, err := history.LoadRecord(resolvedGrew)
	if err != nil || !found {
		t.Fatalf("truncated transcript record unreadable: found=%t err=%v", found, err)
	}
	if len(record.Rows) != 0 {
		t.Errorf("stale usage rows survived truncation: %d", len(record.Rows))
	}

	// An unterminated trailing fragment is retained at the complete-line
	// boundary: the cursor's offset stays short of the file size while AtEOF
	// holds, and More must settle while idle. Completing the fragment must
	// resume the file.
	f, err = os.OpenFile(grew, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"type":"message"`); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 5; pass++ {
		now = now.Add(2 * time.Minute)
		collect.Run(context.Background(), req, fx)
	}
	index, err = history.LoadIndex()
	if err != nil {
		t.Fatal(err)
	}
	if index.More {
		t.Errorf("More never settled with an unterminated trailing fragment")
	}
	if !index.Files[resolvedGrew].AtEOF {
		t.Errorf("trailing fragment lost AtEOF")
	}
}

// A genuinely unreadable transcript must keep honest cache_unreadable
// coverage even while the scan converges on the readable files.
func TestHistoryUnreadableFileKeepsCoverageWhileConverging(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "pi")
	content := `{"type":"session","version":3,"id":"pi-session","cwd":"/work/demo"}` + "\n" +
		`{"type":"message","id":"one","timestamp":"2026-12-08T10:00:00Z","message":{"role":"assistant","model":"model","usage":{"input":1,"output":1}}}` + "\n"
	readable := filepath.Join(home, "agent", "sessions", "demo", "readable.jsonl")
	if err := os.MkdirAll(filepath.Dir(readable), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(readable, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(home, "agent", "sessions", "demo", "unreadable.jsonl")
	if err := os.WriteFile(unreadable, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := usagecache.New(filepath.Join(dir, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	history, _ := store.History()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	fx := edge.Effects{Clock: func() time.Time { return now }, Store: store, History: boardusage.NewHistoryDecoder()}
	// Discovery canonicalizes the home, so the Open stub must match the
	// resolved transcript path (macOS maps /var to /private/var).
	resolved, err := filepath.EvalSymlinks(unreadable)
	if err != nil {
		t.Fatal(err)
	}
	fx.History = &historyUnreadableFile{HistoryDecoder: fx.History, path: resolved}
	req := collect.Request{Interval: time.Minute, Deadline: time.Second,
		History: collect.History{Homes: map[string][]string{"pi": {home}}, Bytes: 1 << 20, Deadline: time.Second}}
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	collect.Run(context.Background(), req, fx)
	if !strings.Contains(logs.String(), "usage history: cache_unreadable") {
		t.Fatalf("genuine unreadable transcript lost its coverage warning: %s", logs.String())
	}
	resolvedReadable, err := filepath.EvalSymlinks(readable)
	if err != nil {
		t.Fatal(err)
	}
	if _, found, err := history.LoadRecord(resolvedReadable); err != nil || !found {
		t.Fatalf("readable transcript was not indexed while an unreadable one was skipped: found=%t err=%v", found, err)
	}
}
