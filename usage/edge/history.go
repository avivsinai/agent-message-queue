package edge

import (
	"context"
	"errors"
	"os"
	"time"
)

// HistoryIndexLimit is the encoded byte ceiling shared by admission and
// atomic persistence. Record bodies are not counted against this ceiling.
const HistoryIndexLimit = 32 << 20

var (
	// ErrHistoryLimit reports a write that would exceed its own read limit.
	ErrHistoryLimit = errors.New("history exceeds its encoded-size limit")
	// ErrHistoryPending reports an incomplete history index. LoadIndex
	// returns its checkpoint metadata with this error for resumable collection.
	ErrHistoryPending = errors.New("history index is pending reconciliation")
)

// HistoryCursor resumes after a complete newline-terminated transcript row.
type HistoryCursor struct {
	Size       int64  `json:"size"`
	MtimeNS    int64  `json:"mtime_ns"`
	Offset     int64  `json:"offset"`
	LastLine   int64  `json:"last_line"`
	Boundary   string `json:"boundary"`
	HeaderHash string `json:"header_hash"`
}

func (c HistoryCursor) Invalid() bool { return c.Size < 0 || c.Offset < 0 || c.Offset > c.Size }

// HistoryFile is a transcript's attribution and durable scan position.
type HistoryFile struct {
	Harness       string `json:"harness"`
	Session       string `json:"session,omitempty"`
	Cwd           string `json:"cwd,omitempty"`
	Parent        string `json:"parent,omitempty"`
	Fingerprint   string `json:"fingerprint"`
	Missing       bool   `json:"missing,omitempty"`
	RecordSize    int64  `json:"record_size,omitempty"`
	RecordMtimeNS int64  `json:"record_mtime_ns,omitempty"`
	Verified      bool   `json:"verified,omitempty"`
	// AtEOF distinguishes a retained partial line from a paused append.
	AtEOF  bool          `json:"at_eof,omitempty"`
	Cursor HistoryCursor `json:"cursor"`
}

// HistoryRecovery is the last processed record filename during an index
// rebuild. Retry requests one complete pass to retry read failures.
type HistoryRecovery struct {
	After string `json:"after,omitempty"`
	Retry bool   `json:"retry,omitempty"`
}

// HistoryIndex is the durable file set and revision. Pending means records
// may be newer than their index entries and recovery must reconcile them. A
// pending or recovering index is not a complete snapshot for a history view.
type HistoryIndex struct {
	Schema   int    `json:"schema"`
	Revision uint64 `json:"revision"`
	More     bool   `json:"more,omitempty"`
	Pending  bool   `json:"pending,omitempty"`
	// Full marks a readable, capacity-limited subset. Its count covers
	// retained records and discovered transcripts omitted from Files.
	Full           bool `json:"full,omitempty"`
	UnindexedFiles int  `json:"unindexed_files,omitempty"`
	// RetryRecovery retries unreadable records on a later, resumable pass.
	// More keeps the published view marked partial while they are unreadable.
	RetryRecovery bool                   `json:"retry_recovery,omitempty"`
	Files         map[string]HistoryFile `json:"files"`
	Recovery      *HistoryRecovery       `json:"recovery,omitempty"`
}

// HistoryRow is one deduped response. Counts are input, output, cache read,
// the rest of cache writes, and one-hour cache writes.
type HistoryRow struct {
	Hash           uint64    `json:"h"`
	At             int64     `json:"a"`
	Line           int64     `json:"l"`
	Refs           [3]uint32 `json:"r"`
	Subagent       bool      `json:"s,omitempty"`
	Prompt         int64     `json:"p,omitempty"`
	Counts         [5]int64  `json:"c,omitempty"`
	Cost           *float64  `json:"cost,omitempty"`
	CostKind       uint8     `json:"cost_kind,omitempty"`
	UnknownVersion bool      `json:"unknown_version,omitempty"`
}

// HistoryRecord contains compact response keys, never transcript content.
type HistoryRecord struct {
	Schema         int          `json:"schema"`
	Path           string       `json:"path"`
	Fingerprint    string       `json:"fingerprint"`
	File           HistoryFile  `json:"file"`
	UnknownVersion int64        `json:"unknown_version,omitempty"`
	Strings        []string     `json:"strings,omitempty"`
	Rows           []HistoryRow `json:"rows,omitempty"`
}

// HistoryPersistence is the durable local transcript history state.
type HistoryPersistence interface {
	TryLock() (release func(), ok bool, err error)
	LoadJournal() (Journal, error)
	SaveJournal(Journal) error
	SetAsideJournal() error
	LoadIndex() (HistoryIndex, error)
	SaveIndex(HistoryIndex) error
	SetAsideIndex() error
	LoadRecord(path string) (HistoryRecord, bool, error)
	SaveRecord(HistoryRecord) error
	StatRecord(path string) (size, mtimeNS int64, err error)
	SetAsideRecord(path string) error
	// CountUnindexedRecords reads only record filenames, not record bodies.
	CountUnindexedRecords(ctx context.Context, indexed map[string]HistoryFile) (int, error)
	// RecoverRecords processes sorted records after a durable cursor and
	// charges their encoded reads to the caller's remaining byte budget.
	// readErrs counts non-corruption record read failures in this pass.
	// deferred counts records awaiting changed source metadata.
	// A non-nil indexed map skips other filenames without opening them.
	// An empty cursor means that all eligible records were examined. Retry
	// requests one complete pass after advancing past read failures. The
	// caller durably commits the batch.
	RecoverRecords(ctx context.Context, after string, budget *int64, indexed map[string]HistoryFile) (files map[string]HistoryFile, next string, retry bool, readErrs, deferred int, err error)
	// RecoverUnreadableRecords checks only known read-failure markers.
	// Unchanged deferred records are not read. One changed record returns
	// for an index checkpoint before another record is examined.
	RecoverUnreadableRecords(ctx context.Context, budget *int64, indexed map[string]HistoryFile) (files map[string]HistoryFile, remaining bool, readErrs, deferred int, err error)
}

// HistoryProvider supplies history state separate from plan facts.
type HistoryProvider interface {
	History() (HistoryPersistence, error)
}

// HistoryCounts is the existing reader's normalized token accounting.
type HistoryCounts struct {
	In, Out, CacheRead, CacheWrite, CacheWrite1h int64
	Cost                                         *float64
	CostKind                                     string
}

// HistoryLine is one usage response and its format support state.
type HistoryLine struct {
	ID, Request, Session string
	At                   time.Time
	Model                string
	Counts               HistoryCounts
	UnknownVersion       bool
}

// HistorySession is the session header used by history collection.
type HistorySession struct {
	ID, Cwd, Parent string
	Verified        bool
}

// HistoryDecoder binds the existing harness readers to collection without
// exposing board types or duplicating their parsers.
type HistoryDecoder interface {
	Fingerprint(harness string) string
	Paths(harness, home string, budget time.Duration) ([]string, bool)
	Open(path string) (*os.File, os.FileInfo, string)
	ClaudeCwd(raw []byte) (string, bool)
	DecodeClaude(raw []byte) (HistoryLine, bool)
	DecodePi(raw []byte, provider string) (HistoryLine, string, bool)
	DecodePiSession(raw []byte) (HistorySession, bool)
}
