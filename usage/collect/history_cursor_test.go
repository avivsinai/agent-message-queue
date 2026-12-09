package collect

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func historyCursorFixture(id string) string {
	return `{"sessionId":"session","requestId":"request-` + id + `","timestamp":"2026-12-08T10:00:00Z","version":"2.1.267","type":"assistant","message":{"id":"` + id + `","model":"claude-sonnet-4-6","usage":{"input_tokens":1,"output_tokens":2}}}` + "\n"
}

func TestHistoryAppendAfterEOFIsCollected(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "claude")
	path := filepath.Join(home, "projects", "demo", "one.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	header := `{"sessionId":"session","timestamp":"2026-12-08T10:00:00Z","cwd":"/work/demo","type":"progress"}` + "\n"
	if err := os.WriteFile(path, []byte(header+historyCursorFixture("one")), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := usagecache.New(filepath.Join(dir, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	fx := edge.Effects{Clock: func() time.Time { return now }, Store: store, History: boardusage.NewHistoryDecoder()}
	Run(context.Background(), Request{Interval: time.Minute, Deadline: time.Second,
		History: History{Homes: map[string][]string{"claude": {home}}, Bytes: 1 << 20, Deadline: time.Second}}, fx)
	history, _ := store.History()
	index, err := history.LoadIndex()
	if err != nil {
		t.Fatal(err)
	}
	file := historyPath{path: path, harness: "claude"}
	decoder := fx.History
	touched, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, touched.ModTime(), touched.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	pass := &historyPass{ctx: context.Background(), deadline: now.Add(5 * time.Second),
		clock: func() time.Time { return now }, bytes: 1 << 20, beforeWrite: func() error { return nil }}
	appended := false
	pass.afterScan = func() error {
		if appended {
			return nil
		}
		appended = true
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if _, err := f.WriteString(historyCursorFixture("two")); err != nil {
			_ = f.Close()
			return err
		}
		return f.Close()
	}
	_, first, err := collectHistoryFile(file, index.Files[path], history, pass, decoder)
	if err != nil || !appended || first == nil || first.record == nil {
		t.Fatalf("late append was not injected: %+v, %v", first, err)
	}
	if !first.record.AtEOF {
		t.Fatal("scan did not reach the injection point at EOF")
	}
	pass.bytes, pass.afterScan = 1<<20, nil
	_, _, err = collectHistoryFile(file, *first.record, history, pass, decoder)
	if err != nil {
		t.Fatal(err)
	}
	record, _, err := history.LoadRecord(path)
	if err != nil || len(record.Rows) != 2 {
		t.Fatalf("late append remained hidden: rows=%d, err=%v", len(record.Rows), err)
	}
}
