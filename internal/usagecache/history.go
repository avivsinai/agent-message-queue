package usagecache

import (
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
	return s.save(historyJournal, journalFileV1{Schema: schema, Journal: journal})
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
	return index, nil
}

func (s *HistoryStore) SaveIndex(index HistoryIndex) error {
	index.Schema = historySchema
	return s.save(historyIndexFile, index)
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
	return s.save(historyRecordName(record.Path), record)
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

// RecoverRecords returns valid retained records for an index rebuild.
func (s *HistoryStore) RecoverRecords() (map[string]HistoryFile, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	out := make(map[string]HistoryFile, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") || name == historyIndexFile || name == historyJournal || strings.Contains(name, ".unreadable") {
			continue
		}
		var record HistoryRecord
		if _, err := s.load(name, maxHistoryRecord, &record); err != nil || validateHistoryRecord(record, record.Path) != nil {
			continue
		}
		if historyRecordName(record.Path) != name {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		record.File.RecordSize, record.File.RecordMtimeNS = info.Size(), info.ModTime().UnixNano()
		out[record.Path] = record.File
	}
	return out, nil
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

func (s *HistoryStore) load(name string, limit int64, value any) (bool, error) {
	f, err := os.Open(filepath.Join(s.dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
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

func (s *HistoryStore) save(name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = fsq.WriteStateFile(s.dir, name, append(data, '\n'), 0600)
	return err
}
