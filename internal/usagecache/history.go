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
	historyViewFile  = "view.json"
	maxHistoryIndex  = edge.HistoryIndexLimit
	maxHistoryRecord = 128 << 20
)

type HistoryCursor = edge.HistoryCursor
type HistoryFile = edge.HistoryFile
type HistoryIndex = edge.HistoryIndex
type HistoryRow = edge.HistoryRow
type HistoryRecord = edge.HistoryRecord

// HistoryStore keeps derived transcript response keys under the existing
// usage store, separate from plan facts and their journal. Opening a store is
// read-only; the first write creates its directory.
type HistoryStore struct {
	dir      string
	dirReady bool
}

// History returns history-v1 behind the public persistence contract.
func (s Store) History() (edge.HistoryPersistence, error) {
	return newHistoryStore(filepath.Join(s.dir, historyDir))
}

func newHistoryStore(dir string) (*HistoryStore, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return &HistoryStore{dir: dir}, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, fmt.Errorf("%s is not a plain directory; refusing", dir)
	}
	return &HistoryStore{dir: dir, dirReady: true}, nil
}

func (s *HistoryStore) ensureDir() error {
	if s.dirReady {
		return nil
	}
	if _, err := New(s.dir); err != nil {
		return err
	}
	s.dirReady = true
	return nil
}

// TryLock takes only history-v1/collector.lock, never the facts collector lock.
func (s *HistoryStore) TryLock() (func(), bool, error) {
	if err := s.ensureDir(); err != nil {
		return nil, false, err
	}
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
	if file.History != nil {
		if err := file.History.Validate(); err != nil {
			return edge.Journal{}, fmt.Errorf("history journal: %w: %v", edge.ErrCorrupt, err)
		}
	}
	if file.HistoryPublish != nil {
		if err := file.HistoryPublish.Validate(); err != nil {
			return edge.Journal{}, fmt.Errorf("history journal: %w: %v", edge.ErrCorrupt, err)
		}
	}
	journal.History = file.History
	journal.HistoryPublish = file.HistoryPublish
	return journal, nil
}

func (s *HistoryStore) SaveJournal(journal edge.Journal) error {
	journal.Dropped = nil
	if journal.History != nil {
		if err := journal.History.Validate(); err != nil {
			return err
		}
	}
	if journal.HistoryPublish != nil {
		if err := journal.HistoryPublish.Validate(); err != nil {
			return err
		}
	}
	return s.save(historyJournal, maxFile, journalFileV1{Schema: schema, Journal: journal})
}

func (s *HistoryStore) SetAsideJournal() error { return s.setAside(historyJournal) }

// LoadHistoryView returns only the locally cached projection. Missing data
// means collection has not published a view; it never causes a source scan.
func (s *HistoryStore) LoadHistoryView() ([]byte, bool, error) {
	var payload json.RawMessage
	found, err := s.load(historyViewFile, maxHistoryIndex, &payload)
	return payload, found, err
}

// StatHistoryView cheaply detects a new derived document without decoding
// buckets, records, source transcripts, or prices.
func (s *HistoryStore) StatHistoryView() (int64, int64, error) {
	info, err := os.Lstat(filepath.Join(s.dir, historyViewFile))
	if err != nil {
		return 0, 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, 0, fmt.Errorf("history view: %w: not a regular file", edge.ErrCorrupt)
	}
	return info.Size(), info.ModTime().UnixNano(), nil
}

// StatHistoryJournal cheaply detects a changed publication attempt without
// decoding collection or transcript state.
func (s *HistoryStore) StatHistoryJournal() (int64, int64, error) {
	info, err := os.Lstat(filepath.Join(s.dir, historyJournal))
	if err != nil {
		return 0, 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, 0, fmt.Errorf("history journal: %w: not a regular file", edge.ErrCorrupt)
	}
	return info.Size(), info.ModTime().UnixNano(), nil
}

// SaveHistoryView accepts one bounded document from the history merger.
func (s *HistoryStore) SaveHistoryView(data []byte) error {
	return s.save(historyViewFile, maxHistoryIndex, json.RawMessage(data))
}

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

var historyIndexLink = os.Link

func (s *HistoryStore) SetAsideIndex() error {
	// Preserve the corrupt source through a link, or a stream copy when the
	// filesystem does not support links. Neither path applies the record cap
	// or buffers the complete file. SaveIndex then atomically replaces the
	// original with the durable pending checkpoint. There is no interval in
	// which readers can observe a missing index.
	file, err := os.Open(filepath.Join(s.dir, historyIndexFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("history index is not a regular file")
	}
	if err != nil {
		_ = file.Close()
		return err
	}
	defer func() { _ = file.Close() }()
	staged, err := os.CreateTemp(s.dir, "."+historyIndexFile+".unreadable.tmp-*")
	if err != nil {
		return err
	}
	stagedPath := staged.Name()
	defer func() { _ = staged.Close() }()
	defer func() { _ = os.Remove(stagedPath) }()
	if err := os.Remove(stagedPath); err != nil {
		return err
	}
	if err := historyIndexLink(filepath.Join(s.dir, historyIndexFile), stagedPath); err != nil {
		// SHORTCUT: on a no-link filesystem, the copy can need free space up to
		// the corrupt index's size. On ENOSPC the pass returns the error and
		// retries on the next pass, preserving the only copy. Retry after
		// freeing disk space.
		// A failed link leaves its destination absent. Recreate the reserved
		// path without truncating an unexpected entry.
		_ = staged.Close()
		fallback, openErr := os.OpenFile(stagedPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if openErr != nil {
			return fmt.Errorf("create corrupt history index backup: %w", openErr)
		}
		staged = fallback
		if _, err := io.Copy(staged, file); err != nil {
			return fmt.Errorf("copy corrupt history index: %w", err)
		}
		if err := staged.Sync(); err != nil {
			return fmt.Errorf("sync corrupt history index backup: %w", err)
		}
	}
	if err := staged.Close(); err != nil {
		return err
	}
	if err := os.Rename(stagedPath, filepath.Join(s.dir, historyIndexFile+".unreadable")); err != nil {
		return fmt.Errorf("preserve corrupt history index backup: %w", err)
	}
	return fsq.SyncDir(s.dir)
}

func historyReservedFile(name string) bool {
	return name == historyIndexFile || name == historyJournal || name == historyViewFile || strings.Contains(name, ".unreadable")
}

type historyUnreadable struct {
	Schema   int    `json:"schema"`
	Size     int64  `json:"size"`
	MtimeNS  int64  `json:"mtime_ns"`
	Mode     uint32 `json:"mode"`
	Failures int    `json:"failures"`
	Path     string `json:"path,omitempty"`
	Repaired bool   `json:"repaired,omitempty"`
}

func (s *HistoryStore) loadUnreadable(name string) (historyUnreadable, bool, error) {
	var marker historyUnreadable
	found, err := s.load(name+".read-failure", 4<<10, &marker)
	if err != nil || !found {
		return historyUnreadable{}, false, err
	}
	if marker.Schema != historySchema && (marker.Schema != historySchema+1 || !marker.Repaired || marker.Path == "") || marker.Size < 0 || marker.MtimeNS < 0 || marker.Failures < 1 {
		return historyUnreadable{}, false, edge.ErrCorrupt
	}
	return marker, true, nil
}

func historyUnreadableMatches(marker historyUnreadable, info os.FileInfo) bool {
	return marker.Size == info.Size() && marker.MtimeNS == info.ModTime().UnixNano() && marker.Mode == uint32(info.Mode())
}

// recoverUnreadable records failed reads by filename and source metadata.
// The second identical failure stops the retry but leaves the file in the
// recovery set. Metadata changes, including a permission repair, permit the
// next read. A repaired record still wins over its stale marker.
func (s *HistoryStore) recoverUnreadable(name string, info os.FileInfo) (bool, bool, error) {
	marker, found, err := s.loadUnreadable(name)
	if err != nil {
		return false, false, err
	}
	failures := 1
	if found && historyUnreadableMatches(marker, info) {
		failures = marker.Failures + 1
	}
	marker = historyUnreadable{Schema: historySchema, Size: info.Size(), MtimeNS: info.ModTime().UnixNano(), Mode: uint32(info.Mode()), Failures: failures}
	if err := s.save(name+".read-failure", 4<<10, marker); err != nil {
		return false, false, err
	}
	return failures < 2, failures >= 2, nil
}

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
		if entry.IsDir() || !strings.HasSuffix(name, ".json") || historyReservedFile(name) || names[name] {
			continue
		}
		count++
	}
	return count, nil
}

// RecoverRecords returns one bounded batch of valid retained records.
// os.ReadDir sorts entries, so a completed batch has a stable resume cursor.
func (s *HistoryStore) RecoverRecords(ctx context.Context, after string, budget *int64, indexed map[string]HistoryFile) (map[string]HistoryFile, string, bool, int, int, error) {
	var indexedNames map[string]bool
	if indexed != nil {
		indexedNames = historyRecordNames(indexed)
	}
	if budget == nil {
		return nil, after, false, 0, 0, errors.New("history recovery requires a byte budget")
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, after, false, 0, 0, err
	}
	out := make(map[string]HistoryFile)
	readErrs, deferred := 0, 0
	processed := false
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") || historyReservedFile(name) || name <= after {
			continue
		}
		if err := ctx.Err(); err != nil {
			return out, after, false, readErrs, deferred, err
		}
		if indexedNames != nil && !indexedNames[name] {
			after = name
			continue
		}
		if processed && *budget <= 0 {
			return out, after, false, readErrs, deferred, nil
		}
		info, err := entry.Info()
		if err != nil {
			readErrs++
			return out, name, true, readErrs, deferred, nil
		}
		// An unchanged deferred failure does not cost another record-body read.
		marker, found, markerErr := s.loadUnreadable(name)
		if markerErr != nil {
			return out, after, false, readErrs, deferred, markerErr
		}
		if found && marker.Failures >= 2 && !marker.Repaired && historyUnreadableMatches(marker, info) {
			deferred++
			after = name
			continue
		}
		// One bounded record can exceed a tiny budget, but must advance.
		processed = true
		*budget -= min(info.Size(), maxHistoryRecord+1)
		var record HistoryRecord
		if _, err := s.loadContext(ctx, name, maxHistoryRecord, &record); err != nil {
			if ctx.Err() != nil {
				return out, after, false, readErrs, deferred, ctx.Err()
			}
			if !errors.Is(err, edge.ErrCorrupt) {
				readErrs++
				retry, unreadable, markerErr := s.recoverUnreadable(name, info)
				if markerErr != nil {
					return out, after, false, readErrs, deferred, markerErr
				}
				if unreadable {
					deferred++
					after = name
					continue
				}
				return out, name, retry, readErrs, deferred, nil
			}
			after = name
			continue
		}
		if err := ctx.Err(); err != nil {
			return out, after, false, readErrs, deferred, err
		}
		after = name
		info, err = entry.Info()
		if err != nil {
			readErrs++
			return out, after, true, readErrs, deferred, nil
		}
		if historyRecordName(record.Path) != name || validateHistoryRecord(record, record.Path) != nil {
			continue
		}
		record.File.RecordSize, record.File.RecordMtimeNS = info.Size(), info.ModTime().UnixNano()
		out[record.Path] = record.File
	}
	return out, "", false, readErrs, deferred, nil
}

// RecoverUnreadableRecords checks read-failure metadata before opening a
// changed record. The caller commits each returned record before another
// index update. A repaired marker is removed only after that commit survives
// in the supplied file set, so a crash cannot turn a valid repair into a
// permanently skipped record.
func (s *HistoryStore) RecoverUnreadableRecords(ctx context.Context, budget *int64, indexed map[string]HistoryFile) (map[string]HistoryFile, bool, int, int, error) {
	out := make(map[string]HistoryFile)
	if budget == nil {
		return out, true, 0, 0, errors.New("history recovery requires a byte budget")
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return out, true, 0, 0, err
	}
	readErrs, deferred := 0, 0
	for position, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".read-failure") {
			continue
		}
		name, markerName := strings.TrimSuffix(entry.Name(), ".read-failure"), entry.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		if position%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return out, true, readErrs, deferred, err
			}
		}
		marker, found, err := s.loadUnreadable(name)
		if err != nil {
			return out, true, readErrs, deferred, err
		}
		if !found {
			continue
		}
		info, err := os.Lstat(filepath.Join(s.dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			deferred++
			continue
		}
		if err != nil {
			return out, true, readErrs + 1, deferred, nil
		}
		if marker.Repaired {
			current, ok := indexed[marker.Path]
			if ok && current.RecordSize == info.Size() && current.RecordMtimeNS == info.ModTime().UnixNano() {
				if err := os.Remove(filepath.Join(s.dir, markerName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return out, true, readErrs, deferred, err
				}
				continue
			}
		} else if marker.Failures >= 2 && historyUnreadableMatches(marker, info) {
			deferred++
			continue
		}
		if marker.Failures < 2 && !marker.Repaired {
			deferred++
			continue
		}
		if *budget <= 0 {
			return out, true, readErrs, deferred, nil
		}
		for attempt := 0; attempt < 2; attempt++ {
			*budget -= min(info.Size(), maxHistoryRecord+1)
			var record HistoryRecord
			if _, err := s.loadContext(ctx, name, maxHistoryRecord, &record); err != nil {
				if ctx.Err() != nil {
					return out, true, readErrs, deferred, ctx.Err()
				}
				if !errors.Is(err, edge.ErrCorrupt) {
					readErrs++
					retry, unreadable, markerErr := s.recoverUnreadable(name, info)
					if markerErr != nil {
						return out, true, readErrs, deferred, markerErr
					}
					if unreadable {
						deferred++
					}
					if !unreadable && retry && attempt == 0 {
						continue
					}
					return out, true, readErrs, deferred, nil
				}
				marker = historyUnreadable{Schema: historySchema, Size: info.Size(), MtimeNS: info.ModTime().UnixNano(), Mode: uint32(info.Mode()), Failures: 2}
				if err := s.save(name+".read-failure", 4<<10, marker); err != nil {
					return out, true, readErrs, deferred, err
				}
				deferred++
				return out, true, readErrs, deferred, nil
			}
			if err := ctx.Err(); err != nil {
				return out, true, readErrs, deferred, err
			}
			info, err = os.Lstat(filepath.Join(s.dir, name))
			if err != nil {
				return out, true, readErrs + 1, deferred, nil
			}
			if historyRecordName(record.Path) != name || validateHistoryRecord(record, record.Path) != nil {
				continue
			}
			marker.Schema, marker.Path, marker.Repaired = historySchema+1, record.Path, true
			if err := s.save(name+".read-failure", 4<<10, marker); err != nil {
				return out, true, readErrs, deferred, err
			}
			record.File.RecordSize, record.File.RecordMtimeNS = info.Size(), info.ModTime().UnixNano()
			out[record.Path] = record.File
			return out, true, readErrs, deferred, nil
		}
	}
	return out, deferred > 0, readErrs, deferred, nil
}

// setAside preserves an invalid file under one bounded recovery name.
func (s *HistoryStore) setAside(name string) error {
	if filepath.Base(name) != name || strings.Contains(name, ".unreadable") {
		return errors.New("invalid history recovery name")
	}
	if err := s.ensureDir(); err != nil {
		return err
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
	if err := s.ensureDir(); err != nil {
		return err
	}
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
