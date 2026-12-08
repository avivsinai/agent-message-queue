package collect_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/collect"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func claudeHistoryHeader() string {
	return `{"sessionId":"file-fallback","timestamp":"2026-12-08T10:00:00Z","cwd":"/work/ignored","type":"queue-operation"}` + "\n"
}

func claudeHistoryFixture(id string, input int64) string {
	return claudeHistoryHeader() +
		`{"sessionId":"from-header","timestamp":"2026-12-08T10:00:00Z","cwd":"/work/demo","type":"progress"}` + "\n" +
		`{"sessionId":"file-id","requestId":"request-` + id + `","timestamp":"2026-12-08T10:00:00Z","version":"2.1.267","type":"assistant","message":{"id":"` + id + `","model":"claude-sonnet-4-6","usage":{"input_tokens":` + jsonInt(input) + `,"output_tokens":2,"cache_creation_input_tokens":7,"cache_creation":{"ephemeral_5m_input_tokens":3,"ephemeral_1h_input_tokens":4},"cache_read_input_tokens":5}}}` + "\n"
}

func jsonInt(value int64) string { return strconv.FormatInt(value, 10) }

func TestHistoryCollectResumesClaudeWithHeaderIdentity(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := usagecache.New(filepath.Join(dir, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "claude")
	path := filepath.Join(home, "projects", "demo", "file-id.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	req := collect.Request{Interval: time.Minute, Deadline: 5 * time.Second,
		History: collect.History{Homes: map[string][]string{"claude": {home}}, Bytes: 4 << 20, Deadline: 5 * time.Second}}
	fx := edge.Effects{Clock: func() time.Time { return clock }, Store: store, History: boardusage.NewHistoryDecoder()}
	history, err := store.History()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(claudeHistoryFixture("one", 60)), 0o600); err != nil {
		t.Fatal(err)
	}
	collect.Run(context.Background(), req, fx)
	record, _, err := history.LoadRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	if record.File.Session != "from-header" || len(record.Rows) != 1 || record.Rows[0].Prompt != 72 {
		t.Fatalf("file metadata and prompt = %+v", record)
	}
	for _, value := range record.Strings {
		if value == "/work/ignored" {
			t.Fatal("used a Claude non-cwd header")
		}
	}
	foundCwd := false
	for _, value := range record.Strings {
		foundCwd = foundCwd || value == "/work/demo"
	}
	if !foundCwd {
		t.Fatal("session identity is missing")
	}
	clock = clock.Add(2 * time.Minute)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	partial := claudeHistoryFixture("two", 0)[len(claudeHistoryHeader()):]
	if _, err := file.WriteString(partial[:len(partial)-1]); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	collect.Run(context.Background(), req, fx)
	afterPartial, _ := history.LoadIndex()
	clock = clock.Add(2 * time.Minute)
	collect.Run(context.Background(), req, fx)
	afterPartialRepeat, _ := history.LoadIndex()
	record, _, _ = history.LoadRecord(path)
	if len(record.Rows) != 1 || afterPartial.Revision != afterPartialRepeat.Revision {
		t.Fatalf("unchanged partial append changed state: %d rows; revision %d -> %d", len(record.Rows), afterPartial.Revision, afterPartialRepeat.Revision)
	}
	file, _ = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = file.WriteString("\n")
	_ = file.Close()
	clock = clock.Add(2 * time.Minute)
	collect.Run(context.Background(), req, fx)
	record, _, _ = history.LoadRecord(path)
	if len(record.Rows) != 2 {
		t.Fatalf("completed append has %d rows", len(record.Rows))
	}
	beforeWarm, _ := history.LoadIndex()
	clock = clock.Add(2 * time.Minute)
	collect.Run(context.Background(), req, fx)
	afterWarm, _ := history.LoadIndex()
	if beforeWarm.Revision != afterWarm.Revision {
		t.Fatalf("unchanged pass changed revision: %d -> %d", beforeWarm.Revision, afterWarm.Revision)
	}
}

func TestHistoryPendingRecoversCommittedRows(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := usagecache.New(filepath.Join(dir, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "claude")
	paths := []string{filepath.Join(home, "projects", "demo", "one.jsonl"), filepath.Join(home, "projects", "demo", "two.jsonl")}
	for i, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(claudeHistoryFixture("response-"+jsonInt(int64(i)), 1)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	clock := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	req := collect.Request{Interval: time.Minute, Deadline: time.Second, History: collect.History{Homes: map[string][]string{"claude": {home}}, Bytes: 1 << 20, Deadline: 5 * time.Second}}
	fx := edge.Effects{Clock: func() time.Time { return clock }, Store: store, History: boardusage.NewHistoryDecoder()}
	collect.Run(context.Background(), req, fx)
	history, _ := store.History()
	index, err := history.LoadIndex()
	if err != nil {
		t.Fatal(err)
	}
	delete(index.Files, paths[1])
	index.Pending = true
	if err := history.SaveIndex(index); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * time.Minute)
	collect.Run(context.Background(), req, fx)
	index, err = history.LoadIndex()
	if err != nil || len(index.Files) != 2 || index.Pending {
		t.Fatalf("recovered index = %+v, %v", index, err)
	}
	record, found, err := history.LoadRecord(paths[1])
	if err != nil || !found || len(record.Rows) != 1 {
		t.Fatalf("recovered committed record = %+v, %t, %v", record, found, err)
	}
}

func TestHistoryTinyBudgetMakesProgress(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := usagecache.New(filepath.Join(dir, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	home, path := filepath.Join(dir, "claude"), filepath.Join(dir, "claude", "projects", "demo", "one.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	content := claudeHistoryFixture("one", 1) + claudeHistoryFixture("two", 2) + claudeHistoryFixture("three", 3)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	req := collect.Request{Interval: time.Minute, Deadline: 5 * time.Second, History: collect.History{Homes: map[string][]string{"claude": {home}}, Bytes: 1100}}
	fx := edge.Effects{Clock: time.Now, Store: store, History: boardusage.NewHistoryDecoder()}
	history, _ := store.History()
	for pass := 1; pass <= 8; pass++ {
		collect.Run(context.Background(), req, fx)
		index, err := history.LoadIndex()
		if err != nil {
			t.Fatal(err)
		}
		if !index.More {
			record, _, _ := history.LoadRecord(path)
			if len(record.Rows) != 3 {
				t.Fatalf("resumed passes collected %d rows; cursor=%+v", len(record.Rows), record.File.Cursor)
			}
			return
		}
	}
	t.Fatal("small budget did not finish")
}
