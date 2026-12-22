package usage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
		lines := []string{`{"sessionId":"from-header","timestamp":"2026-12-08T10:00:00Z","cwd":"/work/demo","type":"progress"}`}
		for response := 0; response < 20; response++ {
			responseID := id + "-" + strconv.Itoa(response)
			lines = append(lines, fmt.Sprintf(`{"sessionId":"session","requestId":"request-%s","timestamp":"2026-12-08T10:00:%02dZ","version":"2.1.267","type":"assistant","message":{"id":"%s","model":"claude-sonnet-4-6","usage":{"input_tokens":%d,"output_tokens":0}}}`, responseID, response, responseID, 10*(i+1)))
		}
		writeFile(t, path, strings.Join(lines, "\n"))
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
	// Seed the saved state with main's literal fingerprint, never the decoder
	// under test. A fingerprint bump must reread the old transcripts.
	const mainV2Fingerprint = "claude|history-v2|version-range=2.1.267..3.0.0"
	for _, path := range paths[:2] {
		record, found, err := history.LoadRecord(path)
		if err != nil || !found || len(record.Rows) != 20 {
			t.Fatalf("saved old-layout record %q: found %v, rows %d, err %v", path, found, len(record.Rows), err)
		}
		record.Fingerprint = mainV2Fingerprint
		record.File.Fingerprint = mainV2Fingerprint
		if err := history.SaveRecord(record); err != nil {
			t.Fatal(err)
		}
		before.Files[path] = record.File
	}
	if err := history.SaveIndex(before); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(paths[2]+".pending", paths[2]); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	{
		collect.Run(context.Background(), req, fx)
		journal, err := history.LoadJournal()
		if err != nil {
			t.Fatal(err)
		}
		if journal.History == nil || journal.History.FilesRead != 1 || journal.History.FilesReused != 2 {
			t.Fatalf("history reads = %+v, want 1 new file read and 2 old files reused", journal.History)
		}
		merged, err := NewHistoryMerger(history).Merge(shipped)
		if err != nil {
			t.Fatal(err)
		}
		var input int64
		for _, bucket := range merged.Buckets {
			input += bucket.Counts.In
			if bucket.Session != "session" {
				t.Fatalf("workflow session = %q, want session", bucket.Session)
			}
		}
		storedRows := 0
		for _, path := range paths {
			record, found, err := history.LoadRecord(path)
			if err != nil || !found {
				t.Fatalf("record %q: found %v, err %v", path, found, err)
			}
			storedRows += len(record.Rows)
			if path != paths[2] && len(record.Rows) != 20 {
				t.Fatalf("saved record %q has %d rows, want all 20 retained", path, len(record.Rows))
			}
		}
		if input != 1200 || storedRows != 60 {
			t.Fatalf("history input = %d in %d stored responses, want 1200 in 60; buckets %+v", input, storedRows, merged.Buckets)
		}
		record, found, err := history.LoadRecord(paths[2])
		if err != nil || !found || len(record.Rows) != 20 || !record.Rows[0].Subagent || record.Strings[record.Rows[0].Refs[0]] != "session" {
			t.Fatalf("workflow record = %+v, found %v, err %v", record, found, err)
		}
		now = now.Add(2 * time.Minute)
	}
}
