package collect

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// Observed defect xge4: a changed decoder fingerprint replaced complete
// records with one-line prefixes, lowering published totals until backfill.
func TestHistoryRebuildRetainsSavedTotalsAndReadsLiveAppend(t *testing.T) {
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
	paths := []string{
		filepath.Join(home, "projects", "demo", "a.jsonl"),
		filepath.Join(home, "projects", "demo", "b.jsonl"),
		filepath.Join(home, "projects", "demo", "z-live.jsonl"),
	}
	for i, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		content := claudeRebuildHeader()
		for row := 0; row < 40; row++ {
			content += historyCursorFixture(fmt.Sprintf("old-%d-%d", i, row))
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	decoder := &historyFingerprintDecoder{HistoryDecoder: boardusage.NewHistoryDecoder(), fingerprint: "old"}
	config := History{Homes: map[string][]string{"claude": {home}}, Bytes: 1 << 20}
	fx := edge.Effects{Clock: func() time.Time { return now }, Store: store, History: decoder}
	run := func() {
		t.Helper()
		journal, loadErr := store.LoadJournal()
		if loadErr != nil {
			t.Fatal(loadErr)
		}
		for i := range journal.Attempts {
			if journal.Attempts[i].Operation == historyOperation {
				journal.Attempts[i].ReservedAt = now.Add(-time.Minute)
			}
		}
		if saveErr := store.SaveJournal(journal); saveErr != nil {
			t.Fatal(saveErr)
		}
		Run(context.Background(), Request{Interval: time.Minute, Deadline: 5 * time.Second, History: config}, fx)
	}
	run()
	total := func() int64 {
		t.Helper()
		var sum int64
		for _, path := range paths {
			record, found, err := history.LoadRecord(path)
			if err != nil || !found {
				t.Fatalf("saved record %s: found=%t err=%v", path, found, err)
			}
			for _, row := range record.Rows {
				sum += row.Counts[0]
			}
		}
		return sum
	}
	droppedHash := historyHash("claude", "old-0-0", "request-old-0-0")
	baseline := total()
	if baseline != 120 {
		t.Fatalf("initial total = %d, want 120", baseline)
	}
	for i, path := range paths {
		live, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := live.WriteString(historyCursorFixture(fmt.Sprintf("new-live-%d", i))); err != nil {
			t.Fatal(err)
		}
		if err := live.Close(); err != nil {
			t.Fatal(err)
		}
	}
	decoder.fingerprint = "new"
	decoder.dropID = "old-0-0"
	decoder.oldRows = 0
	now = now.Add(2 * time.Minute)
	config.Bytes = 1
	run()
	if got := total(); got < baseline {
		t.Fatalf("first rebuild pass lowered saved total from %d to %d", baseline, got)
	}
	if got := total(); got != baseline+2 {
		t.Fatalf("live append total = %d, want %d after one dropped row", got, baseline+2)
	}
	if decoder.oldRows != 40 {
		t.Fatalf("first rebuild pass decoded %d old rows, want 40", decoder.oldRows)
	}
	for pass := 1; pass < 6; pass++ {
		run()
		if got := total(); got < baseline {
			t.Fatalf("pass %d lowered saved total from %d to %d", pass+1, baseline, got)
		}
		allNew := true
		for i, path := range paths {
			wantRows := 41
			if i == 0 {
				wantRows = 40
			}
			record, _, err := history.LoadRecord(path)
			if err != nil || record.Fingerprint != "new" || len(record.Rows) != wantRows {
				allNew = false
			}
		}
		if allNew {
			break
		}
	}
	for i, path := range paths[:2] {
		wantRows := 41
		if i == 0 {
			wantRows = 40
		}
		record, _, err := history.LoadRecord(path)
		if err != nil || record.Fingerprint != "new" || len(record.Rows) != wantRows {
			t.Fatalf("rebuild %d did not converge: fingerprint=%q rows=%d err=%v", i, record.Fingerprint, len(record.Rows), err)
		}
	}
	record, _, err := history.LoadRecord(paths[2])
	if err != nil || len(record.Rows) != 41 || record.Fingerprint != "new" {
		t.Fatalf("live append did not settle: fingerprint=%q rows=%d err=%v", record.Fingerprint, len(record.Rows), err)
	}
	if got := total(); got != baseline+2 {
		t.Fatalf("final total = %d, want %d after one dropped row", got, baseline+2)
	}
	record, _, err = history.LoadRecord(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range record.Rows {
		if row.Hash == droppedHash {
			t.Fatal("row dropped by the new decoder survived the full rebuild")
		}
	}
	if decoder.oldRows != 120 {
		t.Fatalf("converged rebuild decoded %d old rows, want 120", decoder.oldRows)
	}
}

func claudeRebuildHeader() string {
	return `{"sessionId":"session","timestamp":"2026-12-08T10:00:00Z","cwd":"/work/demo","type":"progress"}` + "\n"
}

type historyFingerprintDecoder struct {
	edge.HistoryDecoder
	fingerprint string
	dropID      string
	oldRows     int
}

func (d *historyFingerprintDecoder) Fingerprint(string) string { return d.fingerprint }

func (d *historyFingerprintDecoder) DecodeClaude(raw []byte) (edge.HistoryLine, bool) {
	if bytes.Contains(raw, []byte("request-old-")) {
		d.oldRows++
	}
	if d.dropID != "" && bytes.Contains(raw, []byte(`"id":"`+d.dropID+`"`)) {
		return edge.HistoryLine{}, false
	}
	return d.HistoryDecoder.DecodeClaude(raw)
}

func TestHistoryLateRebuildRetainsSavedRowsUntilCovered(t *testing.T) {
	for _, kind := range []string{"header", "boundary", "same-size"} {
		t.Run(kind, func(t *testing.T) {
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
			path := filepath.Join(home, "projects", "demo", "session.jsonl")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(claudeRebuildHeader()+historyCursorFixture("old")), 0o600); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
			fx := edge.Effects{Clock: func() time.Time { return now }, Store: store, History: boardusage.NewHistoryDecoder()}
			config := History{Homes: map[string][]string{"claude": {home}}, Bytes: 1 << 20, Deadline: 5 * time.Second}
			run := func() {
				t.Helper()
				journal, loadErr := store.LoadJournal()
				if loadErr != nil {
					t.Fatal(loadErr)
				}
				for i := range journal.Attempts {
					if journal.Attempts[i].Operation == historyOperation {
						journal.Attempts[i].ReservedAt = now.Add(-time.Minute)
					}
				}
				if saveErr := store.SaveJournal(journal); saveErr != nil {
					t.Fatal(saveErr)
				}
				Run(context.Background(), Request{Interval: time.Minute, Deadline: 5 * time.Second, History: config}, fx)
			}
			run()
			before, _, err := history.LoadRecord(path)
			if err != nil || len(before.Rows) != 1 {
				t.Fatalf("baseline record: rows=%d err=%v", len(before.Rows), err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			replacement := claudeRebuildHeader() + historyCursorFixture("old")
			switch kind {
			case "header":
				replacement = strings.Replace(replacement, `"sessionId":"session"`, `"sessionId":"updated"`, 1)
			case "same-size":
				replacement = claudeRebuildHeader() + historyCursorFixture("new")
			default:
				replacement = strings.Replace(replacement, `"output_tokens":2`, `"output_tokens":3`, 1)
			}
			if len(replacement) != int(info.Size()) {
				t.Fatalf("replacement size = %d, want %d", len(replacement), info.Size())
			}
			if err := os.WriteFile(path, []byte(replacement), 0o600); err != nil {
				t.Fatal(err)
			}
			later := info.ModTime().Add(time.Second)
			if err := os.Chtimes(path, later, later); err != nil {
				t.Fatal(err)
			}
			now = now.Add(2 * time.Minute)
			config.Bytes, config.Deadline = 1, 0
			run()
			after, _, err := history.LoadRecord(path)
			if err != nil || len(after.Rows) != 1 {
				t.Fatalf("late replacement saved an incomplete record: before=%+v after=%+v err=%v", before.Rows, after.Rows, err)
			}
		})
	}
}
