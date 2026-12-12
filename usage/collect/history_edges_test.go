package collect_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage"
	"github.com/avivsinai/agent-message-queue/usage/collect"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func historyFixturePaths(t *testing.T) (string, string, string, usagecache.Store) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(dir, "usage")
	store, err := usagecache.New(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "claude")
	path := filepath.Join(home, "projects", "demo", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	return dir, home, path, store
}

func historyEffects(clock *time.Time, store usagecache.Store) edge.Effects {
	return edge.Effects{Clock: func() time.Time { return *clock }, Store: store, History: boardusage.NewHistoryDecoder()}
}

type historySpyStore struct {
	edge.Persistence
	history edge.HistoryPersistence
	loads   int
	loadErr error
}

func (s *historySpyStore) History() (edge.HistoryPersistence, error) {
	return &historyLoadCounter{HistoryPersistence: s.history, loads: &s.loads, parent: s}, nil
}

type historyLoadCounter struct {
	edge.HistoryPersistence
	loads  *int
	parent *historySpyStore
}

func (s *historyLoadCounter) LoadRecord(path string) (edge.HistoryRecord, bool, error) {
	*s.loads++
	if s.parent.loadErr != nil {
		return edge.HistoryRecord{}, false, s.parent.loadErr
	}
	return s.HistoryPersistence.LoadRecord(path)
}

func TestFactsCollectOnEveryPassWhileHistoryIsDue(t *testing.T) {
	_, home, _, store := historyFixturePaths(t)
	now := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	calls := 0
	fx := historyEffects(&now, store)
	fx.Command = func(_ context.Context, _ edge.Command) edge.CommandReply {
		calls++
		return edge.CommandReply{Stdout: []byte(`{"loggedIn":true,"subscriptionType":"pro","authMethod":"claude.ai","rateLimitTier":"default"}`), ExitCode: usage.Some(0)}
	}
	req := collect.Request{Claude: collect.Claude{Bin: "claude", Homes: []string{home}},
		Interval: time.Minute, Deadline: time.Second,
		History: collect.History{Homes: map[string][]string{"claude": {home}}, Deadline: time.Second}}
	for i := 0; i < 4; i++ {
		now = now.Add(10 * time.Minute)
		collect.Run(context.Background(), req, fx)
	}
	if calls != 4 {
		t.Fatalf("history due suppressed facts: %d provider commands in 4 passes", calls)
	}
	for i := 0; i < 12; i++ {
		now = now.Add(10 * time.Minute)
		collect.Run(context.Background(), req, fx)
	}
	history, err := store.History()
	if err != nil {
		t.Fatal(err)
	}
	journal, err := history.LoadJournal()
	if err != nil || len(journal.Attempts) > 8 {
		t.Fatalf("history journal is not pruned: %d attempts, %v", len(journal.Attempts), err)
	}
}

func TestHistoryRetainsAndCountsUnknownVersion(t *testing.T) {
	_, home, path, store := historyFixturePaths(t)
	content := strings.ReplaceAll(claudeHistoryFixture("unverified", 1), `"version":"2.1.267"`, `"version":"2.1.0"`)
	synthetic := strings.ReplaceAll(claudeHistoryFixture("unknown-synthetic", 0)[len(claudeHistoryHeader()):], `"version":"2.1.267"`, `"version":"2.1.0"`)
	content += strings.ReplaceAll(synthetic, `"model":"claude-sonnet-4-6"`, `"model":"<synthetic>"`)
	// The same API response can repeat per content block; it counts once.
	content += strings.ReplaceAll(claudeHistoryFixture("unverified", 1)[len(claudeHistoryHeader()):], `"version":"2.1.267"`, `"version":"2.1.0"`)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	got := collect.Run(context.Background(), collect.Request{Interval: time.Minute, Deadline: time.Second,
		History: collect.History{Homes: map[string][]string{"claude": {home}}, Bytes: 1 << 20, Deadline: time.Second}}, historyEffects(&now, store))
	if len(got.Failures) != 0 {
		t.Fatalf("history notice leaked into plan facts: %+v", got.Failures)
	}
	history, _ := store.History()
	record, _, err := history.LoadRecord(path)
	if err != nil || len(record.Rows) != 2 || record.UnknownVersion != 2 || !record.Rows[0].UnknownVersion || !record.Rows[1].UnknownVersion {
		t.Fatalf("unknown-version row = %+v, %v", record, err)
	}
	if record.Fingerprint != boardusage.NewHistoryDecoder().Fingerprint("claude") {
		t.Fatalf("fingerprint does not track the reader version range: %q", record.Fingerprint)
	}
}

func TestHistorySkipsOverlongLineAndAdvances(t *testing.T) {
	_, home, path, store := historyFixturePaths(t)
	header := `{"sessionId":"session","timestamp":"2026-12-08T10:00:00Z","cwd":"/work/demo","type":"progress"}` + "\n"
	content := claudeHistoryHeader() + header + "{\"type\":\"user\",\"message\":\"" + strings.Repeat("x", 17<<20) + "\"}\n" + claudeHistoryFixture("after", 1)[len(claudeHistoryHeader()):]
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	collect.Run(context.Background(), collect.Request{Interval: time.Minute, Deadline: 5 * time.Second,
		History: collect.History{Homes: map[string][]string{"claude": {home}}, Bytes: 32 << 20, Deadline: 5 * time.Second}}, historyEffects(&now, store))
	history, _ := store.History()
	record, _, err := history.LoadRecord(path)
	if err != nil || len(record.Rows) != 1 || record.File.Cursor.Offset != record.File.Cursor.Size {
		t.Fatalf("overlong line blocked later rows: cursor=%+v, rows=%d, %v", record.File.Cursor, len(record.Rows), err)
	}
}

func TestHistoryTouchedPartialUsesStatFastPath(t *testing.T) {
	_, home, path, store := historyFixturePaths(t)
	initial := claudeHistoryFixture("one", 1)
	if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	fx := historyEffects(&now, store)
	req := collect.Request{Interval: time.Minute, Deadline: time.Second,
		History: collect.History{Homes: map[string][]string{"claude": {home}}, Bytes: 1 << 20, Deadline: time.Second}}
	collect.Run(context.Background(), req, fx)
	history, _ := store.History()
	record, _, err := history.LoadRecord(path)
	if err != nil || len(record.Rows) != 1 {
		t.Fatal(err)
	}
	recordSize, recordMtime, err := history.StatRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	appended := claudeHistoryFixture("two", 2)[len(claudeHistoryHeader()):]
	appended = appended[strings.IndexByte(appended, '\n')+1:]
	partial := strings.TrimSuffix(appended, "\n")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(partial); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if err := os.Chtimes(path, info.ModTime(), info.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	collect.Run(context.Background(), req, fx)
	index, err := history.LoadIndex()
	if err != nil {
		t.Fatal(err)
	}
	entry := index.Files[path]
	if entry.Cursor.Offset != record.File.Cursor.Offset || entry.Cursor.LastLine != record.File.Cursor.LastLine || entry.Cursor.Boundary != record.File.Cursor.Boundary {
		t.Fatalf("partial tail moved the complete-line cursor: before=%+v after=%+v", record.File.Cursor, entry.Cursor)
	}
	if entry.Cursor.Size != info.Size() || entry.Cursor.MtimeNS != info.ModTime().Add(time.Second).UnixNano() {
		t.Fatalf("partial tail did not retain its source identity: %+v", entry.Cursor)
	}
	if entry.RecordSize != recordSize || entry.RecordMtimeNS != recordMtime {
		t.Fatal("metadata update rewrote a row record")
	}
	// A subsequent identical touched partial file takes the stat path.
	spy := &historySpyStore{Persistence: store, history: history}
	fx.Store = spy
	now = now.Add(2 * time.Minute)
	collect.Run(context.Background(), req, fx)
	if spy.loads != 0 {
		t.Fatalf("touched partial file decoded %d records", spy.loads)
	}
	if err := os.WriteFile(path, append([]byte(initial+partial), '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	collect.Run(context.Background(), req, fx)
	record, _, err = history.LoadRecord(path)
	if err != nil || len(record.Rows) != 2 || record.File.Cursor.Offset != record.File.Cursor.Size {
		t.Fatalf("completed partial row was not collected: %+v, %v", record, err)
	}
}

func TestHistoryCountsOversizedHeaderOnce(t *testing.T) {
	_, home, path, store := historyFixturePaths(t)
	oversized := `{"type":"user","message":"` + strings.Repeat("x", 17<<20) + `"}` + "\n"
	content := oversized + claudeHistoryFixture("one", 1)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	var notices bytes.Buffer
	output, flags := log.Writer(), log.Flags()
	log.SetOutput(&notices)
	log.SetFlags(0)
	defer func() { log.SetOutput(output); log.SetFlags(flags) }()
	now := time.Now()
	fx := historyEffects(&now, store)
	req := collect.Request{Interval: time.Minute, Deadline: time.Second,
		History: collect.History{Homes: map[string][]string{"claude": {home}}, Bytes: 64 << 20, Deadline: time.Second}}
	collect.Run(context.Background(), req, fx)
	if !strings.Contains(notices.String(), "usage history: malformed") || strings.Contains(notices.String(), "1 transcript rows exceed the line limit") {
		t.Fatalf("oversized header notice = %q", notices.String())
	}
	history, _ := store.History()
	index, err := history.LoadIndex()
	if err != nil {
		t.Fatal(err)
	}
	old := index.Files[path]
	if old.Cursor.HeaderHash == "" {
		t.Fatal("oversized prefix prevented header discovery")
	}
	if err := os.WriteFile(path, []byte(content+claudeHistoryFixture("two", 2)[len(claudeHistoryHeader()):]), 0600); err != nil {
		t.Fatal(err)
	}
	notices.Reset()
	now = now.Add(2 * time.Minute)
	collect.Run(context.Background(), req, fx)
	if strings.Contains(notices.String(), "transcript rows exceed the line limit") {
		t.Fatalf("unchanged oversized header was reported again: %q", notices.String())
	}
	index, err = history.LoadIndex()
	if err != nil || index.Files[path].Cursor.HeaderHash != old.Cursor.HeaderHash {
		t.Fatal("unchanged header hash was not retained")
	}
	record, _, err := history.LoadRecord(path)
	if err != nil || len(record.Rows) != 2 {
		t.Fatalf("append failed after an oversized header: %+v, %v", record, err)
	}
}

func TestHistoryHeaderlessFileIsReused(t *testing.T) {
	_, home, path, store := historyFixturePaths(t)
	content := `{"type":"summary","summary":"no attribution","sessionId":"session"}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	req := collect.Request{Interval: time.Minute, Deadline: time.Second, History: collect.History{Homes: map[string][]string{"claude": {home}}, Bytes: 1 << 20, Deadline: time.Second}}
	collect.Run(context.Background(), req, historyEffects(&now, store))
	history, _ := store.History()
	index, _ := history.LoadIndex()
	now = now.Add(2 * time.Minute)
	spy := &historySpyStore{Persistence: store, history: history}
	fx := historyEffects(&now, store)
	fx.Store = spy
	collect.Run(context.Background(), req, fx)
	if spy.loads != 0 {
		t.Fatalf("warm pass decoded %d records", spy.loads)
	}
	after, _ := history.LoadIndex()
	record, _, err := history.LoadRecord(path)
	if err != nil || len(record.Rows) != 0 || index.Revision != after.Revision {
		t.Fatalf("headerless file retries forever: record=%+v, revisions=%d/%d, %v", record, index.Revision, after.Revision, err)
	}
}

func TestHistoryRebuildsUnchangedCorruptRecord(t *testing.T) {
	dir, home, path, store := historyFixturePaths(t)
	if err := os.WriteFile(path, []byte(claudeHistoryFixture("one", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	req := collect.Request{Interval: time.Minute, Deadline: time.Second, History: collect.History{Homes: map[string][]string{"claude": {home}}, Bytes: 1 << 20, Deadline: time.Second}}
	collect.Run(context.Background(), req, historyEffects(&now, store))
	history, _ := store.History()
	sum := sha256.Sum256([]byte(path))
	name := hex.EncodeToString(sum[:]) + ".json"
	if err := os.WriteFile(filepath.Join(dir, "usage", "history-v1", name), []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(10 * time.Minute)
	collect.Run(context.Background(), req, historyEffects(&now, store))
	if _, err := os.Stat(filepath.Join(dir, "usage", "history-v1", name+".unreadable")); err != nil {
		t.Fatalf("corrupt record was not set aside: %v", err)
	}
	record, _, err := history.LoadRecord(path)
	if err != nil || len(record.Rows) != 1 {
		t.Fatalf("unchanged source was not rebuilt: %+v, %v", record, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "usage", "history-v1", name), []byte("corrupt again"), 0600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(10 * time.Minute)
	collect.Run(context.Background(), req, historyEffects(&now, store))
	index, err := history.LoadIndex()
	if err != nil {
		t.Fatal(err)
	}
	if _, kept := index.Files[path]; kept {
		t.Fatal("deleted transcript with corrupt record remains in the index")
	}
	if _, err := os.Stat(filepath.Join(dir, "usage", "history-v1", name+".unreadable")); err != nil {
		t.Fatalf("deleted corrupt record was not set aside: %v", err)
	}
}

func TestHistoryPiForkHashesAndIdlessOffsets(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "pi")
	paths := []string{filepath.Join(home, "agent", "sessions", "demo", "a.jsonl"), filepath.Join(home, "agent", "sessions", "demo", "b.jsonl")}
	if err := os.MkdirAll(filepath.Dir(paths[0]), 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		content := `{"type":"session","version":3,"id":"pi-session","parentSession":"parent-session","cwd":"/work/demo"}` + "\n" +
			`{"type":"message","id":"same","timestamp":"2026-12-08T10:00:00Z","message":{"role":"assistant","arguments":{"pattern":"model_change"},"model":"model","usage":{"input":1,"output":1}}}` + "\n" +
			`{"type":"message","timestamp":"2026-12-08T10:01:00Z","message":{"role":"assistant","model":"model","usage":{"input":2,"output":1}}}` + "\n"
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := usagecache.New(filepath.Join(dir, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	req := collect.Request{Interval: time.Minute, Deadline: time.Second, History: collect.History{Homes: map[string][]string{"pi": {home}}, Bytes: 1 << 20, Deadline: time.Second}}
	collect.Run(context.Background(), req, historyEffects(&now, store))
	history, _ := store.History()
	a, _, err := history.LoadRecord(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	b, _, _ := history.LoadRecord(paths[1])
	if a.File.Parent != "parent-session" || len(a.Rows) != 2 || len(b.Rows) != 2 {
		t.Fatalf("pi session records = %+v, %+v", a.File, b.File)
	}
	shared := 0
	for _, row := range a.Rows {
		for _, other := range b.Rows {
			if row.Hash == other.Hash {
				shared++
			}
		}
	}
	if shared != 1 {
		t.Fatalf("fork and idless rows have %d shared hashes, want 1", shared)
	}
}

func TestHistoryPiReplacementChangesIdentityAndSupport(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "pi")
	path := filepath.Join(home, "agent", "sessions", "demo", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	row := `{"type":"message","id":"same","timestamp":"2026-12-08T10:00:00Z","message":{"role":"assistant","model":"model","usage":{"input":1,"output":1}}}` + "\n"
	old := `{"type":"session","version":3,"id":"old-session","cwd":"/work/old"}` + "\n" + row + row + row
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := usagecache.New(filepath.Join(dir, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	fx := historyEffects(&now, store)
	req := collect.Request{Interval: time.Minute, Deadline: time.Second, History: collect.History{Homes: map[string][]string{"pi": {home}}, Bytes: 1 << 20, Deadline: time.Second}}
	collect.Run(context.Background(), req, fx)
	replacement := `{"type":"session","version":2,"id":"new-session","cwd":"/work/new"}` + "\n" + row
	if err := os.WriteFile(path, []byte(replacement), 0600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	collect.Run(context.Background(), req, fx)
	history, _ := store.History()
	record, _, err := history.LoadRecord(path)
	if err != nil || record.File.Session != "new-session" || record.File.Cwd != "/work/new" || record.File.Verified {
		t.Fatalf("replacement retained stale identity: %+v, %v", record.File, err)
	}
	if record.UnknownVersion != 1 || len(record.Rows) != 1 || !record.Rows[0].UnknownVersion {
		t.Fatalf("unsupported pi format was not retained: %+v", record)
	}
}

func TestHistoryMissingHomeHonorsByteBudget(t *testing.T) {
	_, home, _, store := historyFixturePaths(t)
	for i := 1; i <= 10; i++ {
		path := filepath.Join(home, "projects", "demo", "response-"+jsonInt(int64(i))+".jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(claudeHistoryFixture("response-"+jsonInt(int64(i)), int64(i))), 0600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	fx := historyEffects(&now, store)
	req := collect.Request{Interval: time.Minute, Deadline: time.Second,
		History: collect.History{Homes: map[string][]string{"claude": {home}}, Bytes: 1 << 20, Deadline: time.Second}}
	collect.Run(context.Background(), req, fx)
	history, _ := store.History()
	if err := os.RemoveAll(home); err != nil {
		t.Fatal(err)
	}
	spy := &historySpyStore{Persistence: store, history: history}
	fx.Store = spy
	req.History.Bytes = 1
	now = now.Add(2 * time.Minute)
	collect.Run(context.Background(), req, fx)
	if spy.loads != 1 {
		t.Fatalf("removed home loaded %d records within one byte-budget pass", spy.loads)
	}
}

func TestHistoryIOErrorKeepsRecord(t *testing.T) {
	_, home, path, store := historyFixturePaths(t)
	if err := os.WriteFile(path, []byte(claudeHistoryFixture("one", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	fx := historyEffects(&now, store)
	req := collect.Request{Interval: time.Minute, Deadline: time.Second, History: collect.History{Homes: map[string][]string{"claude": {home}}, Bytes: 1 << 20, Deadline: time.Second}}
	collect.Run(context.Background(), req, fx)
	history, _ := store.History()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	spy := &historySpyStore{Persistence: store, history: history, loadErr: os.ErrPermission}
	fx.Store = spy
	now = now.Add(2 * time.Minute)
	collect.Run(context.Background(), req, fx)
	index, err := history.LoadIndex()
	if err != nil {
		t.Fatal(err)
	}
	if _, kept := index.Files[path]; !kept {
		t.Fatal("generic record read error discarded history")
	}
}
