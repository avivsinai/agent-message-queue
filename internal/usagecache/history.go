package usagecache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

const (
	historySchema    = 1
	historyDir       = "history-v1"
	historyIndexFile = "index.json"
	historyJournal   = "journal.json"
	maxHistoryIndex  = 32 << 20
	maxHistoryRecord = 128 << 20
)

type HistoryCursor = edge.HistoryCursor
type HistoryFile = edge.HistoryFile
type HistoryIndex = edge.HistoryIndex
type HistoryRow = edge.HistoryRow
type HistoryRecord = edge.HistoryRecord

// HistoryStore keeps derived transcript response keys under the existing
// usage store, separate from plan facts and their journal.
type HistoryStore struct{ dir string }

// History returns history-v1 behind the public persistence contract.
func (s Store) History() (edge.HistoryPersistence, error) {
	return newHistoryStore(filepath.Join(s.dir, historyDir))
}

func newHistoryStore(dir string) (*HistoryStore, error) {
	if _, err := New(dir); err != nil {
		return nil, err
	}
	return &HistoryStore{dir: dir}, nil
}

// TryLock takes only history-v1/collector.lock, never the facts collector lock.
func (s *HistoryStore) TryLock() (func(), bool, error) {
	return (Store{dir: s.dir}).TryLock()
}

func (s *HistoryStore) LoadJournal() (edge.Journal, error) {
	var file journalFileV1
	found, err := s.load(historyJournal, maxFile, &file)
	if err != nil || !found {
		return edge.Journal{}, err
	}
	if file.Schema != schema {
		return edge.Journal{}, fmt.Errorf("history journal: %w: schema %d", edge.ErrCorrupt, file.Schema)
	}
	var journal edge.Journal
	for _, attempt := range file.Attempts {
		if err := complete(attempt); err != nil {
			journal.Dropped = append(journal.Dropped, "history attempt: "+err.Error())
			continue
		}
		journal.Attempts = append(journal.Attempts, attempt)
	}
	return journal, nil
}

func (s *HistoryStore) SaveJournal(journal edge.Journal) error {
	return s.save(historyJournal, maxFile, journalFileV1{Schema: schema, Journal: journal})
}

func (s *HistoryStore) SetAsideJournal() error { return s.setAside(historyJournal) }

func (s *HistoryStore) LoadIndex() (HistoryIndex, error) {
	var index HistoryIndex
	found, err := s.load(historyIndexFile, maxHistoryIndex, &index)
	if err != nil || !found {
		return HistoryIndex{}, err
	}
	if index.Schema != historySchema {
		return HistoryIndex{}, fmt.Errorf("history index: %w: schema %d", edge.ErrCorrupt, index.Schema)
	}
	if index.Pending || index.Recovery != nil {
		return index, edge.ErrHistoryPending
	}
	return index, nil
}

func (s *HistoryStore) SaveIndex(index HistoryIndex) error {
	index.Schema = historySchema
	return s.save(historyIndexFile, maxHistoryIndex, index)
}

func (s *HistoryStore) SetAsideIndex() error { return s.setAside(historyIndexFile) }

func historyRecordName(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:]) + ".json"
}

func (s *HistoryStore) LoadRecord(path string) (HistoryRecord, bool, error) {
	var record HistoryRecord
	found, err := s.load(historyRecordName(path), maxHistoryRecord, &record)
	if err != nil || !found {
		return HistoryRecord{}, false, err
	}
	if err := validateHistoryRecord(record, path); err != nil {
		return HistoryRecord{}, false, fmt.Errorf("history record: %w: %v", edge.ErrCorrupt, err)
	}
	return record, true, nil
}

func validateHistoryRecord(record HistoryRecord, path string) error {
	switch {
	case record.Schema != historySchema:
		return errors.New("unknown schema")
	case record.Path != path || filepath.Base(path) == "." || strings.Contains(path, "\x00"):
		return errors.New("invalid path")
	case record.Fingerprint == "" || record.File.Cursor.Invalid():
		return errors.New("invalid fingerprint or cursor")
	case len(record.Strings) > 1<<24 || len(record.Rows) > 1<<25:
		return errors.New("record exceeds entry bounds")
	}
	for _, row := range record.Rows {
		for _, ref := range row.Refs {
			if int(ref) >= len(record.Strings) {
				return errors.New("string reference out of bounds")
			}
		}
	}
	return nil
}

func (s *HistoryStore) SaveRecord(record HistoryRecord) error {
	record.Schema = historySchema
	if err := validateHistoryRecord(record, record.Path); err != nil {
		return err
	}
	return s.save(historyRecordName(record.Path), maxHistoryRecord, record)
}

// StatRecord verifies a cached record without decoding its rows. This is
// the cheap validation path for an unchanged transcript and a deleted file.
func (s *HistoryStore) StatRecord(path string) (int64, int64, error) {
	if filepath.Base(path) == "." || strings.Contains(path, "\x00") {
		return 0, 0, errors.New("invalid history record path")
	}
	info, err := os.Lstat(filepath.Join(s.dir, historyRecordName(path)))
	if err != nil {
		return 0, 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, 0, fmt.Errorf("history record: %w: not a regular file", edge.ErrCorrupt)
	}
	return info.Size(), info.ModTime().UnixNano(), nil
}

func (s *HistoryStore) SetAsideRecord(path string) error {
	if filepath.Base(path) == "." || strings.Contains(path, "\x00") {
		return errors.New("invalid history record path")
	}
	return s.setAside(historyRecordName(path))
}

// CountUnindexedRecords counts record files outside the indexed file set.
// It deliberately reads no record bodies, so a capacity checkpoint needs no
// data budget and repeated full-history checks do not re-read retained rows.
func historyRecordNames(indexed map[string]HistoryFile) map[string]bool {
	names := make(map[string]bool, len(indexed))
	for path := range indexed {
		names[historyRecordName(path)] = true
	}
	return names
}

func (s *HistoryStore) CountUnindexedRecords(ctx context.Context, indexed map[string]HistoryFile) (int, error) {
	names := historyRecordNames(indexed)
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") || name == historyIndexFile || name == historyJournal || strings.Contains(name, ".unreadable") || names[name] {
			continue
		}
		count++
	}
	return count, nil
}

// RecoverRecords returns one bounded batch of valid retained records.
// os.ReadDir sorts entries, so a completed batch has a stable resume cursor.
func (s *HistoryStore) RecoverRecords(ctx context.Context, after string, budget *int64, indexed map[string]HistoryFile) (map[string]HistoryFile, string, bool, error) {
	var indexedNames map[string]bool
	if indexed != nil {
		indexedNames = historyRecordNames(indexed)
	}
	if budget == nil {
		return nil, after, false, errors.New("history recovery requires a byte budget")
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, after, false, err
	}
	out := make(map[string]HistoryFile)
	processed := false
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") || name == historyIndexFile || name == historyJournal || strings.Contains(name, ".unreadable") || name <= after {
			continue
		}
		if err := ctx.Err(); err != nil {
			return out, after, false, err
		}
		if indexedNames != nil && !indexedNames[name] {
			after = name
			continue
		}
		if processed && *budget <= 0 {
			return out, after, false, nil
		}
		// One bounded record can exceed a tiny budget, but must advance.
		processed = true
		info, err := entry.Info()
		if err != nil {
			return out, name, true, nil
		}
		*budget -= min(info.Size(), maxHistoryRecord+1)
		var record HistoryRecord
		if _, err := s.loadContext(ctx, name, maxHistoryRecord, &record); err != nil {
			if ctx.Err() != nil {
				return out, after, false, ctx.Err()
			}
			if !errors.Is(err, edge.ErrCorrupt) {
				return out, name, true, nil
			}
			after = name
			continue
		}
		if err := ctx.Err(); err != nil {
			return out, after, false, err
		}
		after = name
		info, err = entry.Info()
		if err != nil {
			return out, after, true, nil
		}
		if historyRecordName(record.Path) != name || validateHistoryRecord(record, record.Path) != nil {
			continue
		}
		record.File.RecordSize, record.File.RecordMtimeNS = info.Size(), info.ModTime().UnixNano()
		out[record.Path] = record.File
	}
	return out, "", false, nil
}

// setAside preserves an invalid file under one bounded recovery name.
func (s *HistoryStore) setAside(name string) error {
	if filepath.Base(name) != name || strings.Contains(name, ".unreadable") {
		return errors.New("invalid history recovery name")
	}
	kept := filepath.Join(s.dir, name+".unreadable")
	if err := os.Remove(kept); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(filepath.Join(s.dir, name), kept); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return fsq.SyncDir(s.dir)
}

type historyContextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r historyContextReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(data)
}

func (s *HistoryStore) load(name string, limit int64, value any) (bool, error) {
	return s.loadContext(context.Background(), name, limit, value)
}

func (s *HistoryStore) loadContext(ctx context.Context, name string, limit int64, value any) (bool, error) {
	f, err := os.Open(filepath.Join(s.dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(historyContextReader{ctx: ctx, r: f}, limit+1))
	if err != nil {
		return false, err
	}
	if len(data) > int(limit) {
		return false, fmt.Errorf("%s: %w: over %d bytes", name, edge.ErrCorrupt, limit)
	}
	if err := json.Unmarshal(data, value); err != nil {
		return false, fmt.Errorf("%s: %w: %v", name, edge.ErrCorrupt, err)
	}
	return true, nil
}

// Keep room for the durable full/capacity marker before an ordinary index
// reaches the physical read limit. The reserve is metadata, not source data.
const historyIndexCapacityReserve = 1 << 10

func (s *HistoryStore) save(name string, limit int64, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	payload := append(data, '\n')
	reserve := int64(0)
	if index, ok := value.(HistoryIndex); name == historyIndexFile && ok && !index.Full {
		reserve = historyIndexCapacityReserve
	}
	if int64(len(payload))+reserve > limit {
		return fmt.Errorf("%s: %w: %d encoded bytes plus %d capacity reserve exceed %d", name, edge.ErrHistoryLimit, len(payload), reserve, limit)
	}
	_, err = fsq.WriteStateFile(s.dir, name, payload, 0600)
	return err
}
