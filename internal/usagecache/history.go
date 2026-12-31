package usagecache

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

const (
	historySchema    = 1
	historyDir       = "history-v1"
	historyIndexFile = "index.json"
	historyJournal   = "journal.json"
	historyViewFile  = "view.json"
	historyStateFile = "merge.state"
	// Each project has one file of this name: model-cost-<hash>.json.
	historyModelCostName = "model-cost"
	historyLockHolder    = "collector.holder"
	// maxModelCostProjects bounds the stored answers of one machine.
	maxModelCostProjects = 16
	maxHistoryIndex      = edge.HistoryIndexLimit
	maxHistoryRecord     = 128 << 20
	maxHistoryState      = 64 << 20
	// The readings of the owner's other computers, for all projects.
	historyRemoteFile = "remote-usage.json"
	historyRemoteLock = "remote-usage.lock"
	maxHistoryRemote  = 64 << 20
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
	root     *os.Root
	rootDir  *os.File
}

// OpenRecordRoot keeps the record directory open for a multi-record read.
// Relative opens avoid resolving the full store path for every record.
func (s *HistoryStore) OpenRecordRoot() (edge.HistoryPersistence, func(), error) {
	root, err := os.OpenRoot(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return s, func() {}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	dir, err := root.Open(".")
	if err != nil {
		_ = root.Close()
		return nil, nil, err
	}
	rooted := *s
	rooted.root = root
	rooted.rootDir = dir
	return &rooted, func() {
		_ = dir.Close()
		_ = root.Close()
	}, nil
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
	release, locked, err := (Store{dir: s.dir}).TryLock()
	if err != nil || !locked {
		return nil, locked, err
	}
	// The name only serves a message, so a failed write is no lock failure.
	holder := filepath.Join(s.dir, historyLockHolder)
	where, _ := os.Getwd()
	_ = os.WriteFile(holder, []byte(strconv.Itoa(os.Getpid())+" "+where), 0o600)
	return func() {
		_ = os.Remove(holder)
		release()
	}, true, nil
}

// LockHolder names the process that holds the history lock, for a message to a
// person. A holder of an older release leaves no name.
func (s *HistoryStore) LockHolder() string {
	data, err := os.ReadFile(filepath.Join(s.dir, historyLockHolder))
	pid, where, _ := strings.Cut(string(data), " ")
	if err != nil || pid == "" {
		return "another process"
	}
	if where == "" {
		return "process " + pid
	}
	return "process " + pid + " in " + where
}

// staleTempAge is far above the time of one write, so a temporary file of this
// age has no writer any more.
const staleTempAge = time.Hour

// RemoveStaleTemps removes the temporary files that killed writers left in
// history-v1. The caller holds the history lock.
func (s *HistoryStore) RemoveStaleTemps(now time.Time) error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	var failed error
	for _, entry := range entries {
		name := entry.Name()
		cut := strings.LastIndex(name, ".tmp-")
		if cut < 2 || !fsq.IsAtomicWriteTempName(name, name[1:cut]) || !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if err == nil && now.Sub(info.ModTime()) > staleTempAge {
			err = os.Remove(filepath.Join(s.dir, name))
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			failed = errors.Join(failed, err)
		}
	}
	return failed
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
	f, err := os.Open(filepath.Join(s.dir, historyViewFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	data, err := readBoundedFile(f, f, maxHistoryIndex)
	if err != nil {
		return nil, false, err
	}
	if len(data) > maxHistoryIndex {
		return nil, false, fmt.Errorf("%s: %w: over %d bytes", historyViewFile, edge.ErrCorrupt, maxHistoryIndex)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || !json.Valid(trimmed) {
		return nil, false, fmt.Errorf("%s: %w: invalid json", historyViewFile, edge.ErrCorrupt)
	}
	return trimmed, true, nil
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

// HashHistoryView computes the SHA-256 digest of the trimmed persisted view
// bytes using a 32 KiB read buffer so callers can verify on-disk view.json
// without loading multi-MB JSON into heap (long whitespace runs buffer up to
// the file bound).
func (s *HistoryStore) HashHistoryView() ([32]byte, bool, error) {
	var zero [32]byte
	f, err := os.Open(filepath.Join(s.dir, historyViewFile))
	if errors.Is(err, fs.ErrNotExist) {
		return zero, false, nil
	}
	if err != nil {
		return zero, false, err
	}
	defer func() { _ = f.Close() }()
	hw := edge.NewTrimmedJSONHashWriter(sha256.New())
	limited := io.LimitReader(f, maxHistoryIndex+1)
	if err := hashHistoryViewStream(hw, limited); err != nil {
		return zero, false, err
	}
	if !hw.Started() {
		return zero, false, fmt.Errorf("%s: %w: invalid json", historyViewFile, edge.ErrCorrupt)
	}
	var sum [32]byte
	hw.Sum(sum[:0])
	return sum, true, nil
}

func hashHistoryViewStream(hw *edge.TrimmedJSONHashWriter, r io.Reader) error {
	buf := make([]byte, 32<<10)
	for {
		n, readErr := r.Read(buf)
		if n > 0 {
			if hw.Total+int64(n) > maxHistoryIndex {
				return fmt.Errorf("%s: %w: over %d bytes", historyViewFile, edge.ErrCorrupt, maxHistoryIndex)
			}
			_, _ = hw.Write(buf[:n])
		}
		if readErr == io.EOF {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

// OpenHistoryView opens the current view for streaming inside a publication
// callback. The atomic writer has not renamed its temporary file yet.
func (s *HistoryStore) OpenHistoryView() (io.ReadCloser, error) {
	return os.Open(filepath.Join(s.dir, historyViewFile))
}

// SaveHistoryViewStream atomically writes a validated history view document
// through a writer callback without an extra Marshal/TrimSpace buffer copy,
// enforcing the size bound and returning the SHA-256 digest of the trimmed JSON
// bytes.
func (s *HistoryStore) SaveHistoryViewStream(write func(io.Writer) error) ([32]byte, error) {
	if err := s.ensureDir(); err != nil {
		return [32]byte{}, err
	}
	var sum [32]byte
	_, err := fsq.WriteStateFileStream(s.dir, historyViewFile, 0600, func(w io.Writer) error {
		hw := edge.NewTrimmedJSONHashWriter(sha256.New())
		lw := &boundedStreamWriter{name: historyViewFile, limit: maxHistoryIndex, w: w, h: hw}
		if err := write(lw); err != nil {
			return err
		}
		if !hw.Started() {
			return fmt.Errorf("%s: %w: invalid json", historyViewFile, edge.ErrCorrupt)
		}
		hw.Sum(sum[:0])
		return nil
	})
	return sum, err
}

// LoadMergeState returns the bytes SaveMergeState stored. The merge state is
// a cache: a missing or damaged file is not found, never an error.
func (s *HistoryStore) LoadMergeState() ([]byte, bool) {
	f, err := os.Open(filepath.Join(s.dir, historyStateFile))
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxHistoryState+1))
	if err != nil || len(data) < sha256.Size || len(data) > maxHistoryState {
		return nil, false
	}
	body, sum := data[:len(data)-sha256.Size], data[len(data)-sha256.Size:]
	if got := sha256.Sum256(body); !bytes.Equal(got[:], sum) {
		return nil, false
	}
	return body, true
}

// SaveMergeState atomically replaces the merge state with what write
// produces, followed by its digest.
func (s *HistoryStore) SaveMergeState(write func(io.Writer) error) error {
	if err := s.ensureDir(); err != nil {
		return err
	}
	_, err := fsq.WriteStateFileStream(s.dir, historyStateFile, 0600, func(w io.Writer) error {
		buffered := bufio.NewWriterSize(w, 64<<10)
		h := sha256.New()
		if err := write(&boundedStreamWriter{name: historyStateFile, limit: maxHistoryState, reserve: sha256.Size, w: buffered, h: h}); err != nil {
			return err
		}
		if _, err := buffered.Write(h.Sum(nil)); err != nil {
			return err
		}
		return buffered.Flush()
	})
	return err
}

// modelCostHistoryFile names the answer of one project. project is any stable
// identity of its board.
func modelCostHistoryFile(project string) string {
	sum := sha256.Sum256([]byte(project))
	return historyModelCostName + "-" + hex.EncodeToString(sum[:16]) + ".json"
}

// LoadModelCostHistory returns the response lines stored for project. A
// missing or damaged file is a miss.
func (s *HistoryStore) LoadModelCostHistory(project string) ([]byte, bool) {
	f, err := os.Open(filepath.Join(s.dir, modelCostHistoryFile(project)))
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxHistoryIndex+1))
	if err != nil || len(data) == 0 || len(data) > maxHistoryIndex || !json.Valid(data) {
		return nil, false
	}
	return data, true
}

// LoadRemoteUsage returns the readings of the other computers, or nil when none
// is stored.
func (s *HistoryStore) LoadRemoteUsage() ([]byte, error) {
	f, err := os.Open(filepath.Join(s.dir, historyRemoteFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := readBoundedFile(f, f, maxHistoryRemote)
	if err == nil && len(data) > maxHistoryRemote {
		err = fmt.Errorf("%s: %w", historyRemoteFile, edge.ErrHistoryLimit)
	}
	return data, err
}

// SaveRemoteUsage atomically replaces the readings of the other computers. Nil
// removes them. The caller holds the lock of TryLockRemoteUsage.
func (s *HistoryStore) SaveRemoteUsage(data []byte) error {
	if data == nil {
		err := os.Remove(filepath.Join(s.dir, historyRemoteFile))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(data) > maxHistoryRemote {
		return fmt.Errorf("%s: %w", historyRemoteFile, edge.ErrHistoryLimit)
	}
	_, err := fsq.WriteStateFile(s.dir, historyRemoteFile, data, 0o600)
	return err
}

// StatRemoteUsage cheaply detects changed readings of the other computers.
func (s *HistoryStore) StatRemoteUsage() (int64, int64, error) {
	info, err := os.Lstat(filepath.Join(s.dir, historyRemoteFile))
	if err != nil {
		return 0, 0, err
	}
	return info.Size(), info.ModTime().UnixNano(), nil
}

// TryLockRemoteUsage lets one process of this computer at a time run the
// commands of the other computers. It is not the history lock, which one
// collection can hold for minutes.
func (s *HistoryStore) TryLockRemoteUsage() (func(), bool, error) {
	if err := s.ensureDir(); err != nil {
		return nil, false, err
	}
	return lock.TryExclusive(filepath.Join(s.dir, historyRemoteLock))
}

// SaveModelCostHistory atomically replaces the answer of project. It keeps the
// most recently written answers of a fixed number of projects. The caller holds
// the history lock.
func (s *HistoryStore) SaveModelCostHistory(project string, data []byte) error {
	name := modelCostHistoryFile(project)
	if len(data) == 0 || !json.Valid(data) {
		return fmt.Errorf("%s: %w", name, edge.ErrCorrupt)
	}
	// Save adds one newline; Load includes it in the same byte ceiling.
	if len(data) > maxHistoryIndex-1 {
		return fmt.Errorf("%s: %w", name, edge.ErrHistoryLimit)
	}
	if err := s.ensureDir(); err != nil {
		return err
	}
	if _, err := fsq.WriteStateFile(s.dir, name, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return s.pruneModelCostHistory(name)
}

// pruneModelCostHistory keeps the file that was written now and the newest
// answers of the other projects.
func (s *HistoryStore) pruneModelCostHistory(written string) error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	others := map[string]time.Time{}
	for _, entry := range entries {
		name := entry.Name()
		if name == written || !entry.Type().IsRegular() || !isModelCostHistory(name) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		others[name] = info.ModTime()
	}
	names := slices.SortedFunc(maps.Keys(others), func(a, b string) int {
		return cmp.Or(others[b].Compare(others[a]), strings.Compare(a, b))
	})
	var failed error
	for i, name := range names {
		// The shared file of older releases has no reader.
		if i < maxModelCostProjects-1 && name != historyModelCostName+".json" {
			continue
		}
		if err := os.Remove(filepath.Join(s.dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			failed = errors.Join(failed, err)
		}
	}
	return failed
}

func isModelCostHistory(name string) bool {
	return strings.HasPrefix(name, historyModelCostName) && strings.HasSuffix(name, ".json")
}

type boundedStreamWriter struct {
	name    string
	limit   int64
	reserve int64
	written int64
	w       io.Writer
	h       io.Writer
}

func (b *boundedStreamWriter) Write(p []byte) (int, error) {
	if b.written+int64(len(p))+b.reserve > b.limit {
		return 0, fmt.Errorf("%s: %w: %d encoded bytes plus %d capacity reserve exceed %d", b.name, edge.ErrHistoryLimit, b.written+int64(len(p)), b.reserve, b.limit)
	}
	n, err := b.w.Write(p)
	b.written += int64(n)
	if n > 0 && b.h != nil {
		_, _ = b.h.Write(p[:n])
	}
	return n, err
}

// SaveHistoryView accepts one bounded document from the history merger.
func (s *HistoryStore) SaveHistoryView(data []byte) error {
	if err := s.ensureDir(); err != nil {
		return err
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || !json.Valid(trimmed) {
		return fmt.Errorf("%s: %w: invalid json", historyViewFile, edge.ErrCorrupt)
	}
	if int64(len(trimmed))+1 > maxHistoryIndex {
		return fmt.Errorf("%s: %w: %d encoded bytes plus %d capacity reserve exceed %d", historyViewFile, edge.ErrHistoryLimit, len(trimmed)+1, 0, maxHistoryIndex)
	}
	var payload []byte
	if cap(trimmed) > len(trimmed) && trimmed[:len(trimmed)+1][len(trimmed)] == '\n' {
		payload = trimmed[:len(trimmed)+1]
	} else {
		payload = make([]byte, len(trimmed)+1)
		copy(payload, trimmed)
		payload[len(trimmed)] = '\n'
	}
	_, err := fsq.WriteStateFile(s.dir, historyViewFile, payload, 0600)
	return err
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

type historyIndexMeta struct {
	Schema         int                   `json:"schema"`
	Revision       uint64                `json:"revision"`
	Pending        bool                  `json:"pending,omitempty"`
	More           bool                  `json:"more,omitempty"`
	Full           bool                  `json:"full,omitempty"`
	UnindexedFiles int                   `json:"unindexed_files,omitempty"`
	RetryRecovery  bool                  `json:"retry_recovery,omitempty"`
	Recovery       *edge.HistoryRecovery `json:"recovery,omitempty"`
}

// LoadIndexMeta reads the durable index header and trailer without decoding
// or buffering its file map: it streams the file and skips the map's bytes.
// It validates only the header fields it returns. The next full LoadIndex
// checks the skipped bytes; the collector runs that decoder on every pass.
func (s *HistoryStore) LoadIndexMeta() (HistoryIndex, error) {
	f, err := s.openFile(historyIndexFile)
	if errors.Is(err, fs.ErrNotExist) {
		return HistoryIndex{}, nil
	}
	if err != nil {
		return HistoryIndex{}, err
	}
	defer func() { _ = f.Close() }()
	counted := &countingReader{r: io.LimitReader(f, maxHistoryIndex+1)}
	members, err := jsonObjectWithout(bufio.NewReaderSize(counted, 64<<10), "files")
	if err == nil && counted.n > maxHistoryIndex {
		err = fmt.Errorf("%s: %w: over %d bytes", historyIndexFile, edge.ErrCorrupt, maxHistoryIndex)
	}
	var meta historyIndexMeta
	if err == nil {
		err = json.Unmarshal(members, &meta)
	}
	if err != nil {
		return HistoryIndex{}, err
	}
	if meta.Schema != historySchema {
		return HistoryIndex{}, fmt.Errorf("history index: %w: schema %d", edge.ErrCorrupt, meta.Schema)
	}
	index := HistoryIndex{
		Schema:         meta.Schema,
		Revision:       meta.Revision,
		Pending:        meta.Pending,
		More:           meta.More,
		Full:           meta.Full,
		UnindexedFiles: meta.UnindexedFiles,
		RetryRecovery:  meta.RetryRecovery,
		Recovery:       meta.Recovery,
	}
	if index.Pending || index.Recovery != nil {
		return index, edge.ErrHistoryPending
	}
	return index, nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// jsonObjectWithout reads one JSON object from r and returns it with the
// member named skip removed. The skipped value is scanned, not kept. Only
// trailing whitespace may follow the object.
func jsonObjectWithout(r *bufio.Reader, skip string) ([]byte, error) {
	c, err := jsonNextByte(r)
	if err != nil {
		return nil, err
	}
	if c != '{' {
		return nil, errors.New("not a JSON object")
	}
	var out, key bytes.Buffer
	out.WriteByte('{')
	kept := 0
	for first := true; ; first = false {
		c, err = jsonNextByte(r)
		if err != nil {
			return nil, err
		}
		if c == '}' && first {
			break
		}
		if c != '"' {
			return nil, errors.New("JSON object key expected")
		}
		key.Reset()
		if err := jsonCopyValue(r, c, &key); err != nil {
			return nil, err
		}
		var name string
		if err := json.Unmarshal(key.Bytes(), &name); err != nil {
			return nil, err
		}
		if c, err = jsonNextByte(r); err != nil || c != ':' {
			return nil, errors.New("JSON object colon expected")
		}
		if c, err = jsonNextByte(r); err != nil {
			return nil, err
		}
		if name == skip {
			err = jsonCopyValue(r, c, nil)
		} else {
			if kept > 0 {
				out.WriteByte(',')
			}
			kept++
			out.Write(key.Bytes())
			out.WriteByte(':')
			err = jsonCopyValue(r, c, &out)
		}
		if err != nil {
			return nil, err
		}
		if c, err = jsonNextByte(r); err != nil {
			return nil, err
		}
		if c == '}' {
			break
		}
		if c != ',' {
			return nil, errors.New("JSON object separator expected")
		}
	}
	out.WriteByte('}')
	if _, err := jsonNextByte(r); err != io.EOF {
		return nil, errors.New("data after the JSON object")
	}
	return out.Bytes(), nil
}

// jsonNextByte returns the next byte that is not JSON whitespace.
func jsonNextByte(r *bufio.Reader) (byte, error) {
	for {
		c, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			return c, nil
		}
	}
}

// jsonCopyValue copies the JSON value that starts with first to w, or skips
// it when w is nil. It tracks strings and nesting only; the copied bytes are
// validated by their decoder.
func jsonCopyValue(r *bufio.Reader, first byte, w *bytes.Buffer) error {
	put := func(c byte) {
		if w != nil {
			w.WriteByte(c)
		}
	}
	put(first)
	switch first {
	case '"':
		return jsonCopyString(r, w)
	case '{', '[':
		for depth := 1; depth > 0; {
			c, err := r.ReadByte()
			if err != nil {
				return io.ErrUnexpectedEOF
			}
			put(c)
			switch c {
			case '"':
				if err := jsonCopyString(r, w); err != nil {
					return err
				}
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
		return nil
	}
	for {
		c, err := r.ReadByte()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if c == ',' || c == '}' || c == ']' || c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			return r.UnreadByte()
		}
		put(c)
	}
}

// jsonCopyString copies the rest of a string whose opening quote was read.
// A quote ends the string unless an odd run of backslashes precedes it; the
// run is counted across buffer-sized chunks.
func jsonCopyString(r *bufio.Reader, w *bytes.Buffer) error {
	carry := 0
	for {
		chunk, err := r.ReadSlice('"')
		if w != nil {
			w.Write(chunk)
		}
		if err != nil && err != bufio.ErrBufferFull {
			return io.ErrUnexpectedEOF
		}
		body := chunk
		if err == nil {
			body = chunk[:len(chunk)-1]
		}
		slashes := 0
		for slashes < len(body) && body[len(body)-1-slashes] == '\\' {
			slashes++
		}
		if slashes == len(body) {
			slashes += carry
		}
		if err == bufio.ErrBufferFull {
			carry = slashes
			continue
		}
		if slashes%2 == 0 {
			return nil
		}
		carry = 0
	}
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
	return name == historyIndexFile || name == historyJournal || name == historyViewFile || isModelCostHistory(name) || strings.Contains(name, ".unreadable")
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
	return s.loadRecord(path, nil)
}

// LoadRecordVersion returns the version of the same open file as the record.
func (s *HistoryStore) LoadRecordVersion(path string) (HistoryRecord, bool, edge.HistoryRecordVersion, error) {
	var version edge.HistoryRecordVersion
	record, found, err := s.loadRecord(path, &version)
	if err != nil {
		return HistoryRecord{}, false, edge.HistoryRecordVersion{}, err
	}
	return record, found, version, nil
}

func (s *HistoryStore) loadRecord(path string, version *edge.HistoryRecordVersion) (HistoryRecord, bool, error) {
	var record HistoryRecord
	found, err := s.loadContextVersion(context.Background(), historyRecordName(path), maxHistoryRecord, &record, version)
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

// VersionRecord returns a stable filesystem identity when available.
func (s *HistoryStore) VersionRecord(path string) (edge.HistoryRecordVersion, error) {
	if filepath.Base(path) == "." || strings.Contains(path, "\x00") {
		return edge.HistoryRecordVersion{}, errors.New("invalid history record path")
	}
	var v fsq.FileVersion
	var stable bool
	var err error
	if s.rootDir != nil {
		v, stable, err = fsq.VersionAt(int(s.rootDir.Fd()), historyRecordName(path), time.Now())
	} else {
		v, stable, err = fsq.LstatVersion(filepath.Join(s.dir, historyRecordName(path)), time.Now())
	}
	if err != nil {
		return edge.HistoryRecordVersion{}, err
	}
	return historyRecordVersion(v, stable)
}

func historyRecordVersion(v fsq.FileVersion, stable bool) (edge.HistoryRecordVersion, error) {
	f := v.Fields()
	version := edge.HistoryRecordVersion{Present: f.Exists, Versioned: stable}
	if f.Exists {
		if f.Mode == nil || *f.Mode&0o170000 != 0o100000 {
			return edge.HistoryRecordVersion{}, errors.New("history record is not a regular file")
		}
		version.Size, version.MtimeNS = *f.Size, *f.MtimeNanos
		version.Device, version.Inode, version.ChangeNS, version.Mode = *f.Device, *f.Inode, *f.CtimeNanos, *f.Mode
	}
	return version, nil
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

func readBoundedFile(f *os.File, r io.Reader, limit int64, knownSize ...int64) ([]byte, error) {
	initial := int64(512)
	if len(knownSize) > 0 {
		if knownSize[0] > 0 {
			initial = min(knownSize[0]+1, limit+1)
		}
	} else if info, err := f.Stat(); err == nil && info.Size() > 0 {
		initial = min(info.Size()+1, limit+1)
	}
	buf := make([]byte, 0, initial)
	limited := io.LimitReader(r, limit+1)
	for {
		if len(buf) == cap(buf) {
			nextCap := min(int64(cap(buf))*2, limit+1)
			if nextCap <= int64(cap(buf)) {
				nextCap = int64(cap(buf)) + 1
			}
			grown := make([]byte, len(buf), nextCap)
			copy(grown, buf)
			buf = grown
		}
		n, err := limited.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func (s *HistoryStore) loadContext(ctx context.Context, name string, limit int64, value any) (bool, error) {
	return s.loadContextVersion(ctx, name, limit, value, nil)
}

func (s *HistoryStore) openFile(name string) (*os.File, error) {
	if s.root != nil {
		return s.root.Open(name)
	}
	return os.Open(filepath.Join(s.dir, name))
}

func (s *HistoryStore) loadContextVersion(ctx context.Context, name string, limit int64, value any, version *edge.HistoryRecordVersion) (bool, error) {
	f, err := s.openFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	knownSize := int64(0)
	if version != nil {
		v, stable, err := fsq.OpenVersion(f, time.Now())
		if err != nil {
			return false, err
		}
		parsed, err := historyRecordVersion(v, stable)
		if err != nil {
			return false, err
		}
		*version = parsed
		knownSize = parsed.Size
	}
	var data []byte
	if version != nil {
		data, err = readBoundedFile(f, historyContextReader{ctx: ctx, r: f}, limit, knownSize)
	} else {
		data, err = readBoundedFile(f, historyContextReader{ctx: ctx, r: f}, limit)
	}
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
	reserve := int64(0)
	if index, ok := value.(HistoryIndex); name == historyIndexFile && ok && !index.Full {
		reserve = historyIndexCapacityReserve
	}
	_, err := fsq.WriteStateFileStream(s.dir, name, 0600, func(w io.Writer) error {
		bw := bufio.NewWriterSize(w, 64<<10)
		lw := &boundedStreamWriter{name: name, limit: limit, reserve: reserve, w: bw}
		if index, ok := value.(HistoryIndex); ok {
			if err := edge.WriteHistoryIndex(lw, index); err != nil {
				return err
			}
		} else if err := json.NewEncoder(lw).Encode(value); err != nil {
			return err
		}
		return bw.Flush()
	})
	return err
}
