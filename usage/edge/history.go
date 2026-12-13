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
// HistoryRecordVersion is filesystem identity for a retained record. Versioned
// is false when the platform cannot provide a stable identity.
type HistoryRecordVersion struct {
	Present   bool
	Size      int64
	MtimeNS   int64
	Device    uint64
	Inode     uint64
	ChangeNS  int64
	Mode      uint32
	Versioned bool
}

// HistoryRecordVersioner is optional. Stores without it use content validation.
type HistoryRecordVersioner interface {
	VersionRecord(path string) (HistoryRecordVersion, error)
}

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

// HistoryPublishAttempt is the latest watch attempt to publish the derived
// history document. Its timestamp records progress even when the derived
// buckets are unchanged. Only the write result is stored here; collection
// failures remain in the pass and view error codes.
type HistoryPublishAttempt struct {
	At        time.Time `json:"at"`
	ErrorCode string    `json:"error_code,omitempty"`
	// SourceTime is retained for journal compatibility. It is informational;
	// the hash-bound document remains the authority for bucket-publication time.
	SourceTime *time.Time `json:"source_time,omitempty"`
	// ViewPass and ViewErrorCodes apply together only when ViewSHA256 matches
	// the current document. The codes pointer preserves explicit recovery.
	ViewPass       *HistoryPass `json:"view_pass,omitempty"`
	ViewErrorCodes *[]string    `json:"view_error_codes,omitempty"`
	ViewSHA256     string       `json:"view_sha256,omitempty"`
}

func (p HistoryPublishAttempt) Validate() error {
	if p.At.IsZero() {
		return errors.New("history publish attempt: missing time")
	}
	if p.ErrorCode != "" && p.ErrorCode != "history_write" {
		return errors.New("history publish attempt: invalid error code")
	}
	if p.SourceTime != nil && p.SourceTime.IsZero() {
		return errors.New("history publish attempt: missing source time")
	}
	if p.ViewErrorCodes == nil {
		if p.ViewSHA256 != "" || p.ViewPass != nil {
			return errors.New("history publish attempt: view digest without codes")
		}
		return nil
	}
	if len(p.ViewSHA256) != 64 {
		return errors.New("history publish attempt: invalid view digest")
	}
	if p.ViewPass != nil {
		if err := p.ViewPass.Validate(); err != nil {
			return err
		}
	}
	for _, char := range p.ViewSHA256 {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return errors.New("history publish attempt: invalid view digest")
		}
	}
	for _, code := range *p.ViewErrorCodes {
		switch code {
		case "cache_read", "cache_write", "collection_error", "unsupported_version", "malformed", "history_recovered", "history_pending", "history_full", "merge_error":
		default:
			return errors.New("history publish attempt: invalid view error code")
		}
	}
	return nil
}

// HistoryPass is the last completed local history pass. Counts cover only
// that pass; FileMissing and other valid retained history stays in the store.
// ErrorCodes are normalized machine codes, not raw operating-system errors.
type HistoryPass struct {
	State                   string    `json:"state"`
	FilesDiscovered         int       `json:"files_discovered"`
	FilesRead               int       `json:"files_read"`
	FilesReused             int       `json:"files_reused"`
	BytesRead               int64     `json:"bytes_read"`
	More                    bool      `json:"more"`
	UnknownVersionResponses int       `json:"unknown_version_responses"`
	MalformedRows           int       `json:"malformed_rows"`
	ReadErrors              int       `json:"read_errors,omitempty"`
	OversizeRecords         int       `json:"oversize_records,omitempty"`
	StartedAt               time.Time `json:"started_at"`
	FinishedAt              time.Time `json:"finished_at"`
	ErrorCodes              []string  `json:"error_codes"`
}

// HistoryProvider supplies history state separate from plan facts.
type HistoryProvider interface {
	History() (HistoryPersistence, error)
}

// Validate checks the persisted pass invariants. A wall-clock step can put
// FinishedAt before StartedAt, so ordering is not an integrity condition.
func (p HistoryPass) Validate() error {
	if p.State != "complete" && p.State != "partial" && p.State != "failed" {
		return errors.New("history pass: invalid state")
	}
	if p.FilesDiscovered < 0 || p.FilesRead < 0 || p.FilesReused < 0 || p.BytesRead < 0 ||
		p.UnknownVersionResponses < 0 || p.MalformedRows < 0 || p.ReadErrors < 0 || p.OversizeRecords < 0 {
		return errors.New("history pass: negative counter")
	}
	if p.StartedAt.IsZero() || p.FinishedAt.IsZero() {
		return errors.New("history pass: missing active interval")
	}
	if p.State == "complete" && p.More {
		return errors.New("history pass: complete pass has remaining work")
	}
	for _, code := range p.ErrorCodes {
		switch code {
		case "cache_read", "cache_write", "collection_error", "unsupported_version", "malformed", "history_recovered", "merge_error":
		default:
			return errors.New("history pass: invalid error code")
		}
	}
	return nil
}

// HistoryViewPersistence stores the derived local view separately from the
// source records and index. Implementations bound bytes and use atomic writes.
type HistoryViewPersistence interface {
	HistoryPersistence
	LoadHistoryView() ([]byte, bool, error)
	SaveHistoryView([]byte) error
	StatHistoryView() (size, mtimeNS int64, err error)
	// StatHistoryJournal cheaply detects publication-status changes without
	// reading any source record or the journal body.
	StatHistoryJournal() (size, mtimeNS int64, err error)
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
