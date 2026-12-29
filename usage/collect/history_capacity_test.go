package collect

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

type historyReviewStore struct {
	edge.HistoryPersistence
	recordLimit                    bool
	indexLimit, failStatAfterWrite bool
	wroteRecord                    bool
	recoverNs, unindexedChecks     int
	saveIndexNs                    int
	beforeSaveIndex                func(edge.HistoryIndex)
	onRecover                      func()
}

func (s *historyReviewStore) SaveIndex(index edge.HistoryIndex) error {
	s.saveIndexNs++
	if s.indexLimit && index.Pending {
		return edge.ErrHistoryLimit
	}
	if s.beforeSaveIndex != nil {
		s.beforeSaveIndex(index)
	}
	return s.HistoryPersistence.SaveIndex(index)
}

func (s *historyReviewStore) CountUnindexedRecords(ctx context.Context, indexed map[string]edge.HistoryFile) (int, error) {
	s.unindexedChecks++
	return s.HistoryPersistence.CountUnindexedRecords(ctx, indexed)
}

func (s *historyReviewStore) SaveRecord(record edge.HistoryRecord) error {
	if s.recordLimit {
		return edge.ErrHistoryLimit
	}
	if err := s.HistoryPersistence.SaveRecord(record); err != nil {
		return err
	}
	s.wroteRecord = true
	return nil
}

func (s *historyReviewStore) StatRecord(path string) (int64, int64, error) {
	if s.wroteRecord && s.failStatAfterWrite {
		s.failStatAfterWrite = false
		return 0, 0, io.ErrUnexpectedEOF
	}
	return s.HistoryPersistence.StatRecord(path)
}

func (s *historyReviewStore) RecoverRecords(ctx context.Context, after string, budget *int64, indexed map[string]edge.HistoryFile) (map[string]edge.HistoryFile, string, bool, int, int, error) {
	s.recoverNs++
	if s.onRecover != nil {
		s.onRecover()
	}
	return s.HistoryPersistence.RecoverRecords(ctx, after, budget, indexed)
}

func historyReviewFixture(t *testing.T) (string, edge.HistoryPersistence) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err := usagecache.New(filepath.Join(dir, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := root.History()
	if err != nil {
		t.Fatal(err)
	}
	return dir, store
}

func historyReviewRecord(path string) edge.HistoryRecord {
	file := edge.HistoryFile{Harness: "claude", Cwd: "/work/demo", Fingerprint: "retained", Missing: true,
		Cursor: edge.HistoryCursor{Size: 1, Offset: 1}}
	return edge.HistoryRecord{Path: path, Fingerprint: file.Fingerprint, File: file,
		Strings: []string{"session", "/work/demo", "claude-sonnet-5-5"},
		Rows:    []edge.HistoryRow{{Hash: 1, At: 1, Refs: [3]uint32{0, 1, 2}, Counts: [5]int64{1}}}}
}

func historyReviewPass(t *testing.T, config History, store edge.HistoryPersistence, decoder edge.HistoryDecoder, now time.Time) (historyStats, error) {
	t.Helper()
	if config.Bytes == 0 {
		config.Bytes = 4 << 20
	}
	return collectHistoryPass(context.Background(), config, store, decoder, func() time.Time { return now }, now.Add(time.Second))
}

func TestHistoryCorruptIndexPublishesPendingBeforeRecovery(t *testing.T) {
	dir, base := historyReviewFixture(t)
	record := historyReviewRecord("/work/retained.jsonl")
	if err := base.SaveRecord(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "usage", "history-v1", "index.json"), []byte("not-json"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	store := &historyReviewStore{HistoryPersistence: base}
	expectedReadErr := edge.ErrCorrupt
	store.beforeSaveIndex = func(next edge.HistoryIndex) {
		_, readErr := store.LoadIndex()
		if !errors.Is(readErr, expectedReadErr) {
			t.Errorf("previous index was unavailable before its atomic replacement: %v", readErr)
		}
	}
	store.onRecover = func() {
		if store.saveIndexNs != 1 {
			t.Errorf("recovery began after %d index writes, want one", store.saveIndexNs)
		}
		cancel()
	}
	now := time.Now()
	_, err := collectHistoryPass(ctx, History{Bytes: 1 << 20}, store, boardusage.NewHistoryDecoder(), func() time.Time { return now }, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	index, err := store.LoadIndex()
	if !errors.Is(err, edge.ErrHistoryPending) || !index.Pending || index.Recovery == nil {
		t.Fatalf("recovery checkpoint was not visible: index=%+v, err=%v", index, err)
	}
	store.onRecover = nil
	expectedReadErr = edge.ErrHistoryPending
	if _, err := historyReviewPass(t, History{}, store, boardusage.NewHistoryDecoder(), now); err != nil {
		t.Fatal(err)
	}
	index, err = store.LoadIndex()
	if err != nil || index.Pending {
		t.Fatalf("retained history did not recover: %+v, %v", index, err)
	}
	record, found, err := store.LoadRecord("/work/retained.jsonl")
	if err != nil || !found || len(record.Rows) != 1 {
		t.Fatalf("deleted-transcript history was lost: found=%t rows=%d err=%v", found, len(record.Rows), err)
	}
	if store.recoverNs != 2 {
		t.Fatalf("recovery did not resume twice: %d calls", store.recoverNs)
	}
}

func TestHistoryCapacityStopsNewPathsAndDoesNotReread(t *testing.T) {
	dir, base := historyReviewFixture(t)
	home := filepath.Join(dir, "claude")
	native := func(name string) string { return filepath.Join(home, "projects", "demo", name+".jsonl") }
	for _, name := range []string{"a", "b", "c"} {
		record := historyReviewRecord(native(name))
		record.File.Cwd = strings.Repeat("x", 11<<20)
		if err := base.SaveRecord(record); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "usage", "history-v1", "index.json"), []byte("not-json"), 0600); err != nil {
		t.Fatal(err)
	}
	store := &historyReviewStore{HistoryPersistence: base}
	now := time.Now()
	if _, err := historyReviewPass(t, History{Bytes: 64 << 20}, store, boardusage.NewHistoryDecoder(), now); err != nil {
		t.Errorf("capacity pass: %v", err)
	}
	index, err := store.LoadIndex()
	if err != nil || !index.Full || index.Pending || index.UnindexedFiles != 1 || len(index.Files) != 2 {
		t.Errorf("capacity checkpoint: %+v, %v", index, err)
	}
	header := `{"sessionId":"session","cwd":"/work/demo","type":"progress","timestamp":"2026-12-08T10:00:00Z"}` + "\n"
	for _, name := range []string{"a", "b", "d"} {
		if err := os.MkdirAll(filepath.Dir(native(name)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(native(name), []byte(header+historyCursorFixture(name)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	config := History{Homes: map[string][]string{"claude": {home}}, Bytes: 64 << 20}
	before := store.recoverNs
	stats, err := historyReviewPass(t, config, store, boardusage.NewHistoryDecoder(), now)
	if err != nil {
		t.Errorf("known-path append: %v", err)
	}
	index, err = store.LoadIndex()
	if err != nil || !index.Full || index.Pending || index.UnindexedFiles != 2 || stats.bytesRead == 0 {
		t.Fatalf("capacity did not admit a known append: index=%+v stats=%+v err=%v", index, stats, err)
	}
	record, found, err := store.LoadRecord(native("a"))
	if err != nil || !found || len(record.Rows) != 1 || record.File.Fingerprint != boardusage.NewHistoryDecoder().Fingerprint("claude") {
		t.Errorf("known path did not advance: found=%t rows=%d file=%+v err=%v", found, len(record.Rows), record.File, err)
	}
	revision := index.Revision
	stats, err = historyReviewPass(t, config, store, boardusage.NewHistoryDecoder(), now)
	index, indexErr := store.LoadIndex()
	if err != nil || indexErr != nil || stats.bytesRead != 0 || store.recoverNs != before || revision != index.Revision || index.UnindexedFiles != 2 {
		t.Fatalf("capacity warm pass re-read or changed state: stats=%+v index=%+v recoveries=%d error=%v/%v", stats, index, store.recoverNs, err, indexErr)
	}
	if _, found, err := store.LoadRecord(native("d")); err != nil || found {
		t.Fatalf("a new path was admitted at capacity: found=%t err=%v", found, err)
	}
}

func TestHistoryCapacityUsesMetadataAndKeepsKnownPaths(t *testing.T) {
	dir, base := historyReviewFixture(t)
	home := filepath.Join(dir, "claude")
	knownPath := filepath.Join(home, "projects", "demo", "known.jsonl")
	if err := os.MkdirAll(filepath.Dir(knownPath), 0700); err != nil {
		t.Fatal(err)
	}
	header := `{"sessionId":"session","cwd":"/work/` + strings.Repeat("c", 4096) + `","type":"progress","timestamp":"2026-12-08T10:00:00Z"}` + "\n"
	if err := os.WriteFile(knownPath, []byte(header+historyCursorFixture("known")), 0600); err != nil {
		t.Fatal(err)
	}
	// Begin at capacity with one indexed native path and one omitted retained record.
	retained := historyReviewRecord("/work/retained.jsonl")
	if err := base.SaveRecord(retained); err != nil {
		t.Fatal(err)
	}
	record := historyReviewRecord(knownPath)
	if err := base.SaveRecord(record); err != nil {
		t.Fatal(err)
	}
	size, mtime, err := base.StatRecord(record.Path)
	if err != nil {
		t.Fatal(err)
	}
	record.File.RecordSize, record.File.RecordMtimeNS = size, mtime
	if err := base.SaveIndex(edge.HistoryIndex{Revision: 1, Full: true, Files: map[string]edge.HistoryFile{record.Path: record.File}}); err != nil {
		t.Fatal(err)
	}
	store := &historyReviewStore{HistoryPersistence: base}
	now := time.Now()
	config := History{Homes: map[string][]string{"claude": {home}}, Bytes: 64 << 20}
	first, err := historyReviewPass(t, config, store, boardusage.NewHistoryDecoder(), now)
	if err != nil {
		t.Fatal(err)
	}
	index, err := store.LoadIndex()
	if err != nil || !index.Full || index.Pending || len(index.Files) != 1 || index.UnindexedFiles != 1 {
		t.Fatalf("full checkpoint: full=%t pending=%t unindexed=%d files=%d err=%v", index.Full, index.Pending, index.UnindexedFiles, len(index.Files), err)
	}
	if _, ok := index.Files[knownPath]; !ok {
		t.Fatal("capacity handling lost the current indexed path")
	}
	newPath := filepath.Join(home, "projects", "demo", "later.jsonl")
	if err := os.WriteFile(newPath, []byte("not read at capacity"), 0600); err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 2; pass++ {
		beforeRevision := index.Revision
		stats, passErr := historyReviewPass(t, config, store, boardusage.NewHistoryDecoder(), now)
		index, err = store.LoadIndex()
		if passErr != nil || err != nil || stats.bytesRead != 0 || store.recoverNs != 0 || index.UnindexedFiles != 2 {
			t.Fatalf("idle capacity pass %d: stats=%+v unindexed=%d err=%v/%v", pass+1, stats, index.UnindexedFiles, passErr, err)
		}
		if pass == 0 && index.Revision == beforeRevision {
			t.Fatal("a new unindexed-file count did not update the revision")
		}
		if pass == 1 && index.Revision != beforeRevision {
			t.Fatalf("unchanged capacity state changed revision: %d -> %d", beforeRevision, index.Revision)
		}
	}
	raw, err := os.OpenFile(knownPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.WriteString(historyCursorFixture("known-append"))
	if closeErr := raw.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	stats, err := historyReviewPass(t, config, store, boardusage.NewHistoryDecoder(), now)
	if err != nil || stats.bytesRead == 0 {
		t.Fatalf("known-path append did not run: stats=%+v err=%v", stats, err)
	}
	updated, found, err := store.LoadRecord(knownPath)
	if err != nil || !found || len(updated.Rows) != 2 {
		t.Fatalf("known-path append was not retained: found=%t rows=%d err=%v", found, len(updated.Rows), err)
	}
	index, err = store.LoadIndex()
	if err != nil || !index.Full || index.Pending || index.UnindexedFiles != 2 {
		t.Fatalf("append checkpoint: full=%t pending=%t unindexed=%d err=%v", index.Full, index.Pending, index.UnindexedFiles, err)
	}
	if _, found, err := store.LoadRecord(newPath); err != nil || found {
		t.Fatalf("new path was admitted at capacity: found=%t err=%v", found, err)
	}
	kept, found, err := store.LoadRecord(retained.Path)
	if err != nil || !found || len(kept.Rows) != 1 {
		t.Fatalf("omitted path lost its retained record: found=%t rows=%d err=%v", found, len(kept.Rows), err)
	}
	if first.bytesRead == 0 {
		t.Fatal("initial capacity fixture did not recover its real record")
	}
}

func TestHistoryRecoveryAdvancesAndRetriesReadFailure(t *testing.T) {
	dir, base := historyReviewFixture(t)
	for _, name := range []string{"a", "b", "c"} {
		if err := base.SaveRecord(historyReviewRecord("/work/" + name + ".jsonl")); err != nil {
			t.Fatal(err)
		}
	}
	if err := base.SaveIndex(edge.HistoryIndex{Pending: true, Recovery: &edge.HistoryRecovery{}, Files: map[string]edge.HistoryFile{}}); err != nil {
		t.Fatal(err)
	}
	store := &historyReviewStore{HistoryPersistence: base}
	entries, err := os.ReadDir(filepath.Join(dir, "usage", "history-v1"))
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, 3)
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") && entry.Name() != "index.json" {
			names = append(names, entry.Name())
		}
	}
	if len(names) != 3 {
		t.Fatalf("expected three retained record names, got %v", names)
	}
	bad := filepath.Join(dir, "usage", "history-v1", names[1])
	good := bad + ".preserved"
	if err := os.Rename(bad, good); err != nil {
		t.Fatal(err)
	}
	readError := filepath.Join(dir, "read-error")
	if err := os.Mkdir(readError, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(readError, bad); err != nil {
		t.Skipf("symlink creation is needed for this read-failure fixture: %v", err)
	}
	now := time.Now()
	stats, err := historyReviewPass(t, History{}, store, boardusage.NewHistoryDecoder(), now)
	if err != nil || stats.errors != 1 || store.recoverNs != 1 {
		t.Fatalf("read failure was not counted once: stats=%+v err=%v", stats, err)
	}
	index, _ := store.LoadIndex()
	if index.Recovery == nil || !index.Recovery.Retry || index.Recovery.After != names[1] {
		t.Fatalf("read failure blocked the recovery cursor: %+v", index)
	}
	stats, err = historyReviewPass(t, History{}, store, boardusage.NewHistoryDecoder(), now)
	if err != nil {
		t.Fatal(err)
	}
	index, _ = store.LoadIndex()
	if err != nil || index.Pending || index.Recovery != nil || !index.RetryRecovery || !index.More {
		t.Fatalf("complete recovery left more than a deferred marker retry: %+v, %v", index, err)
	}
	if stats.errors != 1 {
		t.Fatalf("the second identical read error was not counted once: %+v", stats)
	}
	stats, err = historyReviewPass(t, History{}, store, boardusage.NewHistoryDecoder(), now)
	index, indexErr := store.LoadIndex()
	if err != nil || indexErr != nil || stats.errors != 0 || index.Pending || index.Recovery != nil || !index.RetryRecovery || !index.More || len(index.Files) != 2 {
		t.Fatalf("deferred record did not publish usable history: stats=%+v index=%+v err=%v/%v", stats, index, err, indexErr)
	}
	markerData, err := os.ReadFile(bad + ".read-failure")
	if err != nil || !strings.Contains(string(markerData), `"failures":2`) {
		t.Fatalf("record read failure was not retained: marker=%q err=%v", markerData, err)
	}
	deferredRevision := index.Revision
	stats, err = historyReviewPass(t, History{}, store, boardusage.NewHistoryDecoder(), now)
	index, indexErr = store.LoadIndex()
	if err != nil || indexErr != nil || stats.errors != 0 || index.Pending || !index.RetryRecovery || !index.More || len(index.Files) != 2 {
		t.Fatalf("unchanged deferred record was retried: stats=%+v index=%+v err=%v/%v", stats, index, err, indexErr)
	}
	if store.recoverNs != 2 || index.Revision != deferredRevision || stats.bytesRead != 0 {
		t.Fatalf("unchanged marker caused full recovery: recoveries=%d revision=%d bytes=%d", store.recoverNs, index.Revision, stats.bytesRead)
	}
	if err := os.Remove(bad); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(good, bad); err != nil {
		t.Fatal(err)
	}
	markerInfo, err := os.Stat(bad)
	if err != nil {
		t.Fatal(err)
	}
	stats, err = historyReviewPass(t, History{}, store, boardusage.NewHistoryDecoder(), now)
	index, indexErr = store.LoadIndex()
	if err != nil || indexErr != nil || stats.errors != 0 || stats.bytesRead != markerInfo.Size() || index.Pending || !index.RetryRecovery || !index.More || len(index.Files) != 3 || store.recoverNs != 2 {
		t.Fatalf("repair caused an untargeted read: stats=%+v index=%+v recoveries=%d err=%v/%v", stats, index, store.recoverNs, err, indexErr)
	}
	stats, err = historyReviewPass(t, History{}, store, boardusage.NewHistoryDecoder(), now)
	repairedRevision := index.Revision
	index, indexErr = store.LoadIndex()
	if err != nil || indexErr != nil || stats.errors != 0 || stats.bytesRead != 0 || index.Pending || index.RetryRecovery || index.More || len(index.Files) != 3 || store.recoverNs != 2 || index.Revision != repairedRevision {
		t.Fatalf("remaining marker scan did not quiesce: stats=%+v index=%+v recoveries=%d err=%v/%v", stats, index, store.recoverNs, err, indexErr)
	}
	stats, err = historyReviewPass(t, History{}, store, boardusage.NewHistoryDecoder(), now)
	index, indexErr = store.LoadIndex()
	if err != nil || indexErr != nil || stats.bytesRead != 0 || index.RetryRecovery || index.More || store.recoverNs != 2 || index.Revision != repairedRevision {
		t.Fatalf("quiescent recovery changed state: stats=%+v index=%+v recoveries=%d err=%v/%v", stats, index, store.recoverNs, err, indexErr)
	}
}

func TestHistoryReadErrorsAreClassifiedOnce(t *testing.T) {
	t.Run("deadline during a large line", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "large.jsonl")
		if err := os.WriteFile(path, []byte(strings.Repeat("x", 2<<20)), 0600); err != nil {
			t.Fatal(err)
		}
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = file.Close() }()
		base := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
		pass := &historyPass{ctx: context.Background(), deadline: base.Add(time.Second), bytes: 1 << 20}
		pass.clock = func() time.Time {
			if pass.bytes <= 0 {
				return base.Add(time.Hour)
			}
			return base
		}
		_, err = historyScan(pass, file, 0, []byte(`"usage"`), func([]byte, int64) {})
		stats := historyStats{more: pass.spent()}
		accountHistoryReadError(&stats, err)
		if !errors.Is(err, context.DeadlineExceeded) || stats.errors != 0 || stats.tooLarge != 0 || !stats.more {
			t.Fatalf("deadline became a read failure: stats=%+v err=%v", stats, err)
		}
	})
	run := func(t *testing.T, store *historyReviewStore) historyStats {
		t.Helper()
		dir, base := historyReviewFixture(t)
		home := filepath.Join(dir, "claude")
		path := filepath.Join(home, "projects", "demo", "one.jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		header := `{"sessionId":"session","cwd":"/work/demo","type":"progress","timestamp":"2026-12-08T10:00:00Z"}` + "\n"
		if err := os.WriteFile(path, []byte(header+historyCursorFixture("one")), 0600); err != nil {
			t.Fatal(err)
		}
		if err := base.SaveIndex(edge.HistoryIndex{Revision: 1}); err != nil {
			t.Fatal(err)
		}
		store.HistoryPersistence = base
		stats, err := historyReviewPass(t, History{Homes: map[string][]string{"claude": {home}}}, store, boardusage.NewHistoryDecoder(), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return stats
	}
	t.Run("record capacity", func(t *testing.T) {
		stats := run(t, &historyReviewStore{recordLimit: true})
		if stats.tooLarge != 1 || stats.errors != 0 {
			t.Fatalf("record limit was counted twice: stats=%+v", stats)
		}
	})
	// Regression for 2qur: a failed stat must not hide a record write,
	// and a readable capacity checkpoint must stop the write.
	t.Run("stat after write", func(t *testing.T) {
		store := &historyReviewStore{failStatAfterWrite: true}
		run(t, store)
		if !store.wroteRecord || store.failStatAfterWrite {
			t.Fatal("did not exercise the post-write stat failure")
		}
		index, err := store.LoadIndex()
		if !errors.Is(err, edge.ErrHistoryPending) && (err != nil || index.Revision <= 1) {
			t.Fatalf("post-write stat failure: revision=%d err=%v", index.Revision, err)
		}
	})
	t.Run("index capacity", func(t *testing.T) {
		store := &historyReviewStore{indexLimit: true}
		run(t, store)
		index, err := store.LoadIndex()
		if err != nil || !index.Full || store.wroteRecord {
			t.Fatalf("capacity checkpoint: full=%t wrote=%t err=%v", index.Full, store.wroteRecord, err)
		}
	})
}

func TestHistoryOversizedCorruptIndexRecovery(t *testing.T) {
	dir, base := historyReviewFixture(t)
	historyPath := "/work/deleted.jsonl"
	if err := base.SaveRecord(historyReviewRecord(historyPath)); err != nil {
		t.Fatal(err)
	}
	// Four times the index cap exercises the old 128 MiB backup read cap
	// without allocating a full fixture on disk.
	const sparseSize int64 = 4*edge.HistoryIndexLimit + 1
	directory := filepath.Join(dir, "usage", "history-v1")
	indexPath := filepath.Join(directory, "index.json")
	prefix := "not-json\n"
	if err := os.WriteFile(indexPath, []byte(prefix), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(indexPath, sparseSize); err != nil {
		t.Fatal(err)
	}
	store := &historyReviewStore{HistoryPersistence: base}
	backupVisible := false
	store.beforeSaveIndex = func(next edge.HistoryIndex) {
		if !next.Pending {
			return
		}
		backupVisible = true
		for _, path := range []string{indexPath, indexPath + ".unreadable"} {
			info, err := os.Stat(path)
			if err != nil {
				t.Errorf("preserved index %s: %v", filepath.Base(path), err)
				continue
			}
			if info.Size() != sparseSize {
				t.Errorf("preserved index %s: size=%d", filepath.Base(path), info.Size())
			}
		}
		backup, err := os.Open(indexPath + ".unreadable")
		if err != nil {
			t.Errorf("preserved backup was not readable: %v", err)
			return
		}
		data := make([]byte, len(prefix))
		if _, err := io.ReadFull(backup, data); err != nil || string(data) != prefix {
			t.Errorf("preserved backup has a different prefix: %q, %v", data, err)
		}
		if err := backup.Close(); err != nil {
			t.Errorf("close preserved backup: %v", err)
		}
		if _, err := store.LoadIndex(); !errors.Is(err, edge.ErrCorrupt) {
			t.Errorf("original index disappeared before its pending checkpoint: %v", err)
		}
	}
	now := time.Now()
	if _, err := historyReviewPass(t, History{}, store, boardusage.NewHistoryDecoder(), now); err != nil {
		t.Fatalf("oversized corrupt index was not set aside: %v", err)
	}
	if !backupVisible {
		t.Fatal("the oversized backup was not visible before recovery")
	}
	index, err := store.LoadIndex()
	if err != nil || index.Pending || index.Recovery != nil || len(index.Files) != 1 || !index.Files[historyPath].Missing {
		t.Fatalf("oversized recovery did not restore retained history: index=%+v err=%v", index, err)
	}
	record, found, err := store.LoadRecord(historyPath)
	if err != nil || !found || len(record.Rows) != 1 || !record.File.Missing {
		t.Fatalf("deleted-transcript record was not retained: found=%t record=%+v err=%v", found, record, err)
	}
	writes, revision := store.saveIndexNs, index.Revision
	stats, err := historyReviewPass(t, History{}, store, boardusage.NewHistoryDecoder(), now)
	next, nextErr := store.LoadIndex()
	if err != nil || nextErr != nil || stats.bytesRead != 0 || store.recoverNs != 1 || store.saveIndexNs != writes || next.Revision != revision {
		t.Fatalf("idle pass repeated index recovery: stats=%+v recoveries=%d writes=%d revisions=%d/%d err=%v/%v", stats, store.recoverNs, store.saveIndexNs, revision, next.Revision, err, nextErr)
	}
}
