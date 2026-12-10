package collect_test

import (
	"bytes"
	"context"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/collect"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// PR #2190: discovery and safe open must use the same canonical home instead
// of rejecting every file below a configured home alias on every pass.
func TestHistorySymlinkedHomeConvergesAndRecovers(t *testing.T) {
	defer log.SetOutput(os.Stderr)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "real-home")
	path := filepath.Join(home, "agent", "sessions", "demo", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	content := `{"type":"session","version":3,"id":"pi-session","cwd":"/work/demo"}` + "\n" +
		`{"type":"message","id":"one","timestamp":"2026-12-08T10:00:00Z","message":{"role":"assistant","model":"model","usage":{"input":1,"output":1}}}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(home, "agent", "sessions", "demo", "unreadable.jsonl")
	if err := os.WriteFile(unreadable, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	belowHome := filepath.Join(home, "agent", "sessions", "demo", "below-home.jsonl")
	if err := os.Symlink(path, belowHome); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	alias := filepath.Join(dir, "home-alias")
	if err := os.Symlink(home, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	store, err := usagecache.New(filepath.Join(dir, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	history, _ := store.History()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	fx := edge.Effects{Clock: func() time.Time { return now }, Store: store, History: boardusage.NewHistoryDecoder()}
	decoder := fx.History
	fx.History = &historyUnreadableFile{HistoryDecoder: decoder, path: unreadable}
	req := collect.Request{Interval: time.Minute, Deadline: time.Second,
		History: collect.History{Homes: map[string][]string{"pi": {alias}}, Bytes: 1 << 20, Deadline: time.Second}}
	for pass := 0; pass < 2; pass++ {
		var logs bytes.Buffer
		log.SetOutput(&logs)
		collect.Run(context.Background(), req, fx)
		log.SetOutput(os.Stderr)
		if !strings.Contains(logs.String(), "transcript reads could not finish") {
			t.Fatalf("pass %d lost genuine unreadable coverage: %s", pass+1, logs.String())
		}
		record, found, err := history.LoadRecord(path)
		if err != nil || !found || len(record.Rows) != 1 {
			t.Fatalf("pass %d did not index the readable transcript: %+v, found=%t, err=%v", pass+1, record, found, err)
		}
		if _, found, err := history.LoadRecord(belowHome); err != nil || found {
			t.Fatalf("below-home symlink was indexed: found=%t, err=%v", found, err)
		}
		now = now.Add(2 * time.Minute)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteString(`{"type":"message","id":"two","timestamp":"2026-12-08T10:01:00Z","message":{"role":"assistant","model":"model","usage":{"input":2,"output":1}}}` + "\n")
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	collect.Run(context.Background(), req, fx)
	record, _, _ := history.LoadRecord(path)
	if len(record.Rows) != 2 {
		t.Fatalf("recovered append has %d rows", len(record.Rows))
	}
	var logs bytes.Buffer
	log.SetOutput(&logs)
	now = now.Add(2 * time.Minute)
	collect.Run(context.Background(), req, fx)
	log.SetOutput(os.Stderr)
	if !strings.Contains(logs.String(), "transcript reads could not finish") {
		t.Fatal("genuinely unreadable transcript lost its coverage failure")
	}
}

type historyUnreadableFile struct {
	edge.HistoryDecoder
	path string
}

func (d *historyUnreadableFile) Open(path string) (*os.File, os.FileInfo, string) {
	if path == d.path {
		return nil, nil, fs.ErrPermission.Error()
	}
	return d.HistoryDecoder.Open(path)
}
