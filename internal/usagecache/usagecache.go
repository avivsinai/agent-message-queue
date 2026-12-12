// Package usagecache is the durable state of usage collection under
// ~/.amq/usage: the collector lock, the coordination journal, and the
// sanitized fact snapshot. Files are mode 0600 in a 0700 directory, every
// write is atomic and synced with its directory before it returns, and only
// facts and attempts are stored: no response body, transcript or credential.
// Transcript history is derived, compact response keys under history-v1; its
// cursor index and per-transcript records follow the same durability rules.
package usagecache

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

const (
	lockFile    = "collector.lock"
	journalFile = "coordination-v1.json"
	factsFile   = "facts-v1.json"
	// schema is the version both files carry; another version is refused.
	schema = 1
	// maxFile bounds a read: both files hold a few records per home.
	maxFile = 4 << 20
)

// Store is the state directory. It implements edge.Persistence.
type Store struct{ dir string }

var _ edge.Persistence = Store{}

// Open is the store at ~/.amq/usage.
func Open() (Store, error) {
	home, err := amqhome.EnsureDir()
	if err != nil {
		return Store{}, err
	}
	return New(filepath.Join(home, "usage"))
}

// OpenReadOnly returns the existing store without creating or syncing any
// directory. A missing ~/.amq or usage directory is an ordinary read error.
func OpenReadOnly() (Store, error) {
	home, err := amqhome.Dir()
	if err != nil {
		return Store{}, err
	}
	if err := existingPlainDir(home); err != nil {
		return Store{}, err
	}
	dir := filepath.Join(home, "usage")
	if err := existingPlainDir(dir); err != nil {
		return Store{}, err
	}
	return Store{dir: dir}, nil
}

func existingPlainDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%s is not a plain directory; refusing", dir)
	}
	return nil
}

// New is the store at dir. A missing dir is created with mode 0700; a
// symlink or a non-directory is refused. The parent is synced on every
// open, so a directory whose creation was not made durable (a crash, or a
// failed sync on an earlier open) is made durable before any file in it
// counts.
func New(dir string) (Store, error) {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return Store{}, err
	}
	if err := existingPlainDir(dir); err != nil {
		return Store{}, err
	}
	if err := fsq.SyncDir(filepath.Dir(dir)); err != nil {
		return Store{}, err
	}
	return Store{dir: dir}, nil
}

// TryLock takes the collector lock without waiting. Where advisory locks
// are unavailable it fails closed with an error, so no collection runs
// unpaced.
func (s Store) TryLock() (func(), bool, error) {
	if !lock.AdvisoryLockAvailable() {
		return nil, false, errors.New("advisory file locks are unavailable on this platform")
	}
	return lock.TryExclusive(filepath.Join(s.dir, lockFile))
}

type journalFileV1 struct {
	Schema int `json:"schema"`
	edge.Journal
}

type factsFileV1 struct {
	Schema int          `json:"schema"`
	Facts  usage.Result `json:"facts"`
}

// LoadJournal reads the journal. A missing file is an empty journal; an
// unreadable or corrupt file is an error. An incomplete attempt is dropped
// and named in Dropped.
func (s Store) LoadJournal() (edge.Journal, error) {
	var f journalFileV1
	ok, err := s.load(journalFile, &f)
	if err != nil || !ok {
		return edge.Journal{}, err
	}
	if f.Schema != schema {
		return edge.Journal{}, fmt.Errorf("%s: %w: schema %d, want %d", journalFile, edge.ErrCorrupt, f.Schema, schema)
	}
	// A rejected attempt is dropped, never a block: the journal must stay
	// usable, and the next save removes the entry for good.
	var j edge.Journal
	for i, a := range f.Attempts {
		if err := complete(a); err != nil {
			j.Dropped = append(j.Dropped, fmt.Sprintf("%s: attempt %d: %v", journalFile, i, err))
			continue
		}
		j.Attempts = append(j.Attempts, a)
	}
	return j, nil
}

// complete checks that an attempt carries every field its hold is computed
// from. A missing field decodes as zero and would hold nothing back, so the
// journal is corrupt rather than read as a shorter hold.
func complete(a usage.Attempt) error {
	switch {
	case a.ID == "" || a.Operation == "" || a.Key.Provider == "" || a.Key.Home == "":
		return errors.New("missing id, operation or key")
	case a.ReservedAt.IsZero() || a.DeadlineAt.IsZero():
		return errors.New("missing reserved_at or deadline_at")
	case a.DeadlineAt.Before(a.ReservedAt):
		return errors.New("deadline_at before reserved_at")
	case a.Interval <= 0:
		return errors.New("missing interval")
	}
	for name, p := range map[string]usage.Presence{"started_at": a.StartedAt.Presence, "finished_at": a.FinishedAt.Presence} {
		if p != usage.Absent && p != usage.Present {
			return fmt.Errorf("%s is %s", name, p)
		}
	}
	if t, ok := a.FinishedAt.Get(); ok && t.IsZero() {
		return errors.New("finished_at is zero")
	}
	if t, ok := a.StartedAt.Get(); ok && t.IsZero() {
		return errors.New("started_at is zero")
	}
	// Times out of order are not refused here: a wall clock set back during
	// a run produces them, and the hold falls back to the reservation's own
	// bound instead of blocking every later run.
	return nil
}

// SaveJournal replaces the journal atomically and durably. It refuses a
// value whose serialized size exceeds maxFile, keeping the last good file.
func (s Store) SaveJournal(j edge.Journal) error {
	return s.save(journalFile, journalFileV1{Schema: schema, Journal: j})
}

// LoadFacts reads the fact snapshot and merges hot-reloaded Claude
// status-line readings. A missing file is an empty Result; an unreadable
// collector snapshot is an error.
func (s Store) LoadFacts() (usage.Result, error) {
	var f factsFileV1
	ok, err := s.load(factsFile, &f)
	if err != nil {
		return usage.Result{}, err
	}
	if ok && f.Schema != schema {
		return usage.Result{}, fmt.Errorf("%s: schema %d, want %d", factsFile, f.Schema, schema)
	}
	return usage.Merge(f.Facts, s.loadStatuslineFacts(time.Now())), nil
}

// SaveFacts replaces collector facts atomically and durably without
// discarding the independently produced Claude status-line snapshot. It
// refuses a value whose serialized size exceeds maxFile, keeping the last good
// file.
func (s Store) SaveFacts(r usage.Result) error {
	r = usageResultWithoutStatusline(r)
	return s.save(factsFile, factsFileV1{Schema: schema, Facts: r})
}

func (s Store) load(name string, v any) (bool, error) {
	f, err := os.Open(filepath.Join(s.dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return false, err
	}
	if len(data) > maxFile {
		return false, fmt.Errorf("%s: %w: over %d bytes", name, edge.ErrCorrupt, maxFile)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return false, fmt.Errorf("%s: %w: %v", name, edge.ErrCorrupt, err)
	}
	return true, nil
}

// keptJournals bounds the journal files set aside as unreadable.
const keptJournals = 3

// SetAsideJournal renames a corrupt journal to <journal>.unreadable-<UTC
// time> in the same directory, which keeps its mode, syncs the directory,
// and removes the oldest other such files by exact name until keptJournals
// remain, the one it just set aside always among them: a wall clock set
// back can name it older than earlier ones.
// Once the rename is durable, the kept path is returned even if pruning
// fails; the error then reports cleanup without losing the usable recovery.
// A journal only paces read-only reads, so losing one costs at worst one
// extra read.
func (s Store) SetAsideJournal() (string, error) {
	prefix := journalFile + ".unreadable-"
	kept := filepath.Join(s.dir, prefix+time.Now().UTC().Format("20060102T150405.000000000Z"))
	if err := os.Rename(filepath.Join(s.dir, journalFile), kept); err != nil {
		return "", err
	}
	if err := fsq.SyncDir(s.dir); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return kept, fmt.Errorf("list recovered journals: %w", err)
	}
	var names []string
	for _, en := range entries {
		if strings.HasPrefix(en.Name(), prefix) && en.Type().IsRegular() && en.Name() != filepath.Base(kept) {
			names = append(names, en.Name())
		}
	}
	sort.Strings(names)
	var cleanupErr error
	for _, name := range names[:max(len(names)-(keptJournals-1), 0)] {
		if err := os.Remove(filepath.Join(s.dir, name)); err != nil {
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove recovered journal %s: %w", name, err))
		}
	}
	if err := fsq.SyncDir(s.dir); err != nil {
		cleanupErr = errors.Join(cleanupErr, fmt.Errorf("sync recovered journal cleanup: %w", err))
	}
	return kept, cleanupErr
}

func (s Store) save(name string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	// The final newline counts toward the same maxFile bound used by load.
	// Reject before the atomic replacement, leaving the previous valid file.
	// The collector reports this reason as a cache-write failure for this pass.
	if len(data)+1 > maxFile {
		return fmt.Errorf("%s: serialized JSON (%d bytes) exceeds usage cache limit %d bytes; previous file kept", name, len(data)+1, maxFile)
	}
	_, err = fsq.WriteStateFile(filepath.Dir(s.dir), filepath.Join(filepath.Base(s.dir), name), append(data, '\n'), 0o600)
	return err
}
