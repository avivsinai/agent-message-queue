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
			switch kind {
			case "header":
				if after.File.Session != "updated" {
					t.Fatalf("header replacement retained session %q", after.File.Session)
				}
			case "same-size":
				want := historyHash("claude", "new", "request-new")
				if after.Rows[0].Hash != want {
					t.Fatalf("same-size replacement retained hash %d, want %d", after.Rows[0].Hash, want)
				}
			default:
				if after.Rows[0].Counts[1] != 3 {
					t.Fatalf("boundary replacement output count = %d, want 3", after.Rows[0].Counts[1])
				}
			}
			stats, err := collectHistoryPass(context.Background(), config, history, fx.History, fx.Clock, now.Add(5*time.Second))
			if err != nil || stats.more || stats.bytesRead != 0 {
				t.Fatalf("complete shorter replacement did not settle: stats=%+v err=%v", stats, err)
			}
		})
	}
}

type historyRebuildLoadCounter struct {
	edge.HistoryPersistence
	loads int
}

func (s *historyRebuildLoadCounter) LoadRecord(path string) (edge.HistoryRecord, bool, error) {
	s.loads++
	return s.HistoryPersistence.LoadRecord(path)
}

func TestHistoryCompleteShorterReplacementConverges(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base, err := usagecache.New(filepath.Join(dir, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := base.History()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "session.jsonl")
	content := claudeRebuildHeader() + historyCursorFixture("old") + historyCursorFixture("later")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	pass := &historyPass{ctx: context.Background(), deadline: now.Add(5 * time.Second), bytes: 1 << 20, clock: func() time.Time { return now }, beforeWrite: func() error { return nil }}
	decoder := boardusage.NewHistoryDecoder()
	file := historyPath{path: path, harness: "claude"}
	_, initial, err := collectHistoryFile(file, edge.HistoryFile{}, history, pass, decoder, false)
	if err != nil || initial == nil {
		t.Fatalf("initial record: update=%+v err=%v", initial, err)
	}
	// The replacement ends at EOF but its final complete line ends before the
	// old cursor. The unterminated final usage row is not saved.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	content = claudeRebuildHeader() + strings.TrimSuffix(historyCursorFixture("old"), "\n")
	content += strings.Repeat(" ", len(claudeRebuildHeader()+historyCursorFixture("old")+historyCursorFixture("later"))-len(content))
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	changed := info.ModTime().Add(time.Second)
	if err := os.Chtimes(path, changed, changed); err != nil {
		t.Fatal(err)
	}
	pass.bytes = 1 << 20
	_, updated, err := collectHistoryFile(file, *initial.record, history, pass, decoder, false)
	if err != nil || updated == nil {
		t.Fatalf("complete shorter replacement was not accepted: update=%+v err=%v", updated, err)
	}
	pass.bytes = 1 << 20
	mode, next, err := collectHistoryFile(file, *updated.record, history, pass, decoder, false)
	if err != nil || next != nil || mode != 0 || pass.bytes != 1<<20 {
		t.Fatalf("settled replacement was read again: mode=%d update=%+v bytes=%d err=%v", mode, next, pass.bytes, err)
	}
}

func TestHistorySpentBudgetLoadsOneProtectedRecord(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base, err := usagecache.New(filepath.Join(dir, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := base.History()
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "claude")
	for _, name := range []string{"a", "b", "c"} {
		path := filepath.Join(home, "projects", "demo", name+".jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(claudeRebuildHeader()+historyCursorFixture(name)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	config := History{Homes: map[string][]string{"claude": {home}}, Bytes: 1 << 20, Deadline: 5 * time.Second}
	decoder := &historyFingerprintDecoder{HistoryDecoder: boardusage.NewHistoryDecoder(), fingerprint: "old"}
	if _, err := collectHistoryPass(context.Background(), config, history, decoder, func() time.Time { return now }, now.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	counted := &historyRebuildLoadCounter{HistoryPersistence: history}
	decoder.fingerprint = "new"
	config.Bytes, config.Deadline = 1, 0
	if _, err := collectHistoryPass(context.Background(), config, counted, decoder, func() time.Time { return now }, now); err != nil {
		t.Fatal(err)
	}
	if counted.loads != 1 {
		t.Fatalf("spent-budget pass loaded %d saved records, want 1", counted.loads)
	}
}

func TestHistoryFingerprintChangeKeepsBoundaryOnPartialAppend(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base, err := usagecache.New(filepath.Join(dir, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := base.History()
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "claude")
	paths := []string{filepath.Join(home, "projects", "demo", "a.jsonl"), filepath.Join(home, "projects", "demo", "b.jsonl")}
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(claudeRebuildHeader()+historyCursorFixture(filepath.Base(path))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	decoder := &historyFingerprintDecoder{HistoryDecoder: boardusage.NewHistoryDecoder(), fingerprint: "old"}
	config := History{Homes: map[string][]string{"claude": {home}}, Bytes: 1 << 20}
	if _, err := collectHistoryPass(context.Background(), config, history, decoder, clock, now.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	before, _, err := history.LoadRecord(paths[1])
	if err != nil || len(before.Rows) != 1 {
		t.Fatalf("baseline rows=%d err=%v", len(before.Rows), err)
	}
	decoder.fingerprint = "new"
	waiting, err := os.OpenFile(paths[1], os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := waiting.WriteString(`{"partial":`); err != nil {
		t.Fatal(err)
	}
	if err := waiting.Close(); err != nil {
		t.Fatal(err)
	}
	config.Bytes, config.Deadline = 1, 0
	if _, err := collectHistoryPass(context.Background(), config, history, decoder, clock, now); err != nil {
		t.Fatal(err)
	}
	after, _, err := history.LoadRecord(paths[1])
	if err != nil || len(after.Rows) != len(before.Rows) || after.File.Cursor.LastLine == 0 || after.File.Cursor.Boundary == "" {
		t.Fatalf("partial append replaced the saved record: before=%+v after=%+v err=%v", before.File, after.File, err)
	}
}

func TestHistoryReplacementDoesNotBlockDecoderRebuild(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base, err := usagecache.New(filepath.Join(dir, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := base.History()
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "claude")
	paths := []string{filepath.Join(home, "projects", "demo", "a.jsonl"), filepath.Join(home, "projects", "demo", "b.jsonl")}
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		content := claudeRebuildHeader() + strings.Repeat(historyCursorFixture(filepath.Base(path)), 50)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	decoder := &historyFingerprintDecoder{HistoryDecoder: boardusage.NewHistoryDecoder(), fingerprint: "old"}
	config := History{Homes: map[string][]string{"claude": {home}}, Bytes: 1 << 20}
	if _, err := collectHistoryPass(context.Background(), config, history, decoder, clock, now.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	// Consume this pass's protected-rebuild allowance before changing the
	// decoder. The replacement file still needs a later round 0 scan.
	decoder.fingerprint = "new"
	config.Bytes, config.Deadline = 1, 0
	if _, err := collectHistoryPass(context.Background(), config, history, decoder, clock, now); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	content := claudeRebuildHeader() + strings.Repeat(historyCursorFixture("rewritten"), 50)
	if err := os.WriteFile(paths[0], []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	changed := info.ModTime().Add(time.Second)
	if err := os.Chtimes(paths[0], changed, changed); err != nil {
		t.Fatal(err)
	}
	before, _, err := history.LoadRecord(paths[1])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := collectHistoryPass(context.Background(), config, history, decoder, clock, now); err != nil {
		t.Fatal(err)
	}
	after, found, err := history.LoadRecord(paths[1])
	if err != nil || !found || after.Fingerprint != "new" || len(after.Rows) != len(before.Rows) {
		t.Fatalf("replacement blocked the guaranteed decoder rebuild: found=%v before=%d rows after=%d rows fingerprint=%q err=%v", found, len(before.Rows), len(after.Rows), after.Fingerprint, err)
	}
}
