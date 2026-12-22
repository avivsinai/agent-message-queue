package usage

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/collect"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// agent-message-queue-fo8i: an existing history index gains workflow children once.
func TestHistoryDecoderAddsWorkflowSubagentsToSavedHistory(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := usagecache.New(filepath.Join(dir, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := store.History()
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "claude")
	session := filepath.Join(home, "projects", "demo", "session")
	paths := []string{
		filepath.Join(home, "projects", "demo", "session.jsonl"),
		filepath.Join(session, "subagents", "agent-direct.jsonl"),
		filepath.Join(session, "subagents", "workflows", "review", "agent-workflow.jsonl"),
	}
	for i, path := range paths {
		id := "workflow-" + string(rune('a'+i))
		writeFile(t, path,
			`{"sessionId":"file-fallback","timestamp":"2026-12-08T10:00:00Z","cwd":"/work/ignored","type":"queue-operation"}`,
			`{"sessionId":"from-header","timestamp":"2026-12-08T10:00:00Z","cwd":"/work/demo","type":"progress"}`,
			`{"sessionId":"session","requestId":"request-`+id+`","timestamp":"2026-12-08T10:00:00Z","version":"2.1.267","type":"assistant","message":{"id":"`+id+`","model":"claude-sonnet-4-6","usage":{"input_tokens":`+strconv.FormatInt(int64(10*(i+1)), 10)+`,"output_tokens":0}}}`)
	}
	now := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	fx := edge.Effects{Clock: func() time.Time { return now }, Store: store, History: NewHistoryDecoder()}
	req := collect.Request{Interval: time.Minute, Deadline: 5 * time.Second,
		History: collect.History{Homes: map[string][]string{"claude": {home}}, Bytes: 1 << 20, Deadline: 5 * time.Second}}

	// The first index is the old saved state: parent and direct child only.
	if err := os.Rename(paths[2], paths[2]+".pending"); err != nil {
		t.Fatal(err)
	}
	collect.Run(context.Background(), req, fx)
	before, err := history.LoadIndex()
	if err != nil || len(before.Files) != 2 {
		t.Fatalf("saved old-layout index = %+v, %v", before.Files, err)
	}
	for _, path := range paths[:2] {
		record, found, err := history.LoadRecord(path)
		if err != nil || !found || len(record.Rows) != 1 {
			t.Fatalf("saved old-layout record %q = %+v, found %v, err %v", path, record, found, err)
		}
	}
	if err := os.Rename(paths[2]+".pending", paths[2]); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	for pass := 0; pass < 2; pass++ {
		collect.Run(context.Background(), req, fx)
		merged, err := NewHistoryMerger(history).Merge(shipped)
		if err != nil {
			t.Fatal(err)
		}
		var input int64
		for _, bucket := range merged.Buckets {
			input += bucket.Counts.In
			if bucket.Session != "session" {
				t.Fatalf("pass %d workflow session = %q, want session", pass, bucket.Session)
			}
		}
		storedRows := 0
		for _, path := range paths {
			record, found, err := history.LoadRecord(path)
			if err != nil || !found {
				t.Fatalf("pass %d record %q: found %v, err %v", pass, path, found, err)
			}
			storedRows += len(record.Rows)
		}
		if input != 60 || storedRows != 3 {
			t.Fatalf("pass %d history input = %d in %d stored responses, want 60 in 3; buckets %+v", pass, input, storedRows, merged.Buckets)
		}
		record, found, err := history.LoadRecord(paths[2])
		if err != nil || !found || len(record.Rows) != 1 || !record.Rows[0].Subagent || record.Strings[record.Rows[0].Refs[0]] != "session" {
			t.Fatalf("pass %d workflow record = %+v, found %v, err %v", pass, record, found, err)
		}
		now = now.Add(2 * time.Minute)
	}
}
