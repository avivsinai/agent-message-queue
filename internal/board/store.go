package board

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// SnapshotSchema v3 is v2 published as a base snapshot plus a journal; a
// binary that reads only the base refuses it instead of publishing over it.
const SnapshotSchema = "amq/board-state/v3"
const v2SnapshotSchema = "amq/board-state/v2"
const legacySnapshotSchema = "amq/board-state/v1"
const snapshotLimit = 64 << 20
const snapshotReserve = 1 << 20

// A publication past snapshotLimit-snapshotReserve first prunes the oldest
// unreferenced history down to pruneTarget, so ingestion continues.
const pruneTarget = (snapshotLimit - snapshotReserve) / 4 * 3

// journalName holds one record per publication since the base snapshot.
const journalName = "journal.jsonl"

var ErrProjectChanged = errors.New("board project identity changed; restart required")

var errSnapshotBound = errors.New("board snapshot capacity reached; ingestion stopped")

const evidenceLimit = 256 << 20

var errEvidenceBound = errors.New("board evidence bound reached; ingestion stopped")

func historyPublicationDetail(err error) string {
	if _, ok := err.(evidenceBoundError); ok {
		return "message history publication stopped: " + errEvidenceBound.Error()
	}
	return PublicCommandDetail("message history publication stopped", err)
}

// evidenceBoundError is errEvidenceBound with the bytes by which staging
// would pass the bound.
type evidenceBoundError struct{ excess int64 }

func (e evidenceBoundError) Error() string        { return errEvidenceBound.Error() }
func (e evidenceBoundError) Is(target error) bool { return target == errEvidenceBound }

// errEvidenceSwept reports that evidence staged for an acquisition was
// removed by a new base before the acquisition was published. Staging again
// recovers it.
var errEvidenceSwept = errors.New("board evidence staged for this refresh was removed before publication; refresh again")

// errPublishedConcurrently reports that another writer published while this
// one held only the commit lock; the caller retries once from a fresh read.
var errPublishedConcurrently = errors.New("board state published by another writer during this update; retrying")

// Store is bound to the authenticated canonical base root for its lifetime.
// It never repairs an existing store or restores a backup implicitly.
type Store struct {
	Dir, BaseRoot, BaseRootID, HostID string
	// ProjectID pins a published project for a long-lived reader or acquisition.
	ProjectID string

	labelKey       []byte
	labelKeyPath   string
	labelKeyInfo   os.FileInfo
	evidenceBudget *evidenceBudget
	// evidenceHold is the reader-owned hold of one view, see HoldEvidence.
	evidenceHold *EvidenceHold
	// baseRootInput preserves the absolute spelling used for path-keyed records.
	baseRootInput string
}

type Snapshot struct {
	// NotifierHandle is the handle floor notices are sent from
	// (`amq-board sync --watch --as <handle>`). It is not a seat: the
	// notifier's own sent mail is alarm traffic, not work evidence.
	NotifierHandle  string                        `json:"notifier_handle,omitempty"`
	HistoryBaseline time.Time                     `json:"history_baseline,omitzero"`
	Observations    map[string]MessageObservation `json:"message_observations,omitempty"`
	// Suggestions is a kept snapshot wire field from the removed local-model
	// suggestions feature. New writes never populate it. The struct shape is
	// kept so a 0.183.0 published snapshot — including any carry-over proposals,
	// fingerprints or attempt state — re-reads with the same keys, ignored.
	Suggestions       SuggestionState              `json:"suggestions"`
	SuggestionIgnored map[string]bool              `json:"suggestion_ignored,omitempty"`
	SuggestionAdopted map[string]string            `json:"suggestion_adopted,omitempty"`
	Facts             map[string]AliasFact         `json:"source_facts"`
	ClaudeLists       map[string]ClaudeListBinding `json:"claude_lists,omitempty"`
	Schema            string                       `json:"schema"`
	BaseRoot          string                       `json:"base_root"`
	BaseRootID        string                       `json:"base_root_id"`
	ProjectID         string                       `json:"project_id"`
	HostID            string                       `json:"host_id"`
	Generation        uint64                       `json:"generation"`
	PublishedAt       time.Time                    `json:"published_at"`
	AwayPeriods       []AwayPeriod                 `json:"away_periods,omitempty"`
	Input             Input                        `json:"input"`
	// ProcessGoneSince is when this board first observed each seat's current
	// continuous process_gone report, keyed "session/handle". It outlives a
	// read that did not see the seat; RosterEntry.ProcessGoneAt publishes it.
	ProcessGoneSince map[string]time.Time `json:"process_gone_since,omitempty"`
	Usage            *UsageView           `json:"usage,omitempty"`
	// ModelObservations are internal native evidence. The public Model copies
	// UsageView, not this snapshot; these observations must not ride that view.
	ModelObservations []usage.ModelObservation `json:"model_observations,omitzero"`
	// ModelUses says which model each seat used, and when. The reports name
	// the model of a task from it. It outlives the conversation records and
	// goes as far back as the task history; it is internal like
	// ModelObservations.
	ModelUses usage.ModelUses `json:"model_uses,omitempty"`
	// modelCostHistory is private exact-row evidence supplied by the local
	// history reader. Native IDs must never cross a publication or face seam.
	baseRootInput           string
	modelCostHistory        map[usage.SessionRef][]edge.HistoryLine
	modelCostHistoryPartial bool
	modelCostReading        *ModelCostReading
	// UsageState is "off" when the board configuration turns the usage
	// read off; it is the only stored word. The not-measured reasons read
	// the usage view itself, per provider.
	UsageState string             `json:"usage_state,omitempty"`
	Tasks      map[string]Task    `json:"tasks"`
	Anchors    map[string]string  `json:"admission_anchors"`
	Aliases    map[string]string  `json:"aliases"`
	Messages   map[string]Message `json:"messages"`
	// AnswerReceipts holds observed drained receipts of recent owner
	// answers, keyed by the exact answer snapshot key. A receipt for another
	// answer of the same question never proves a read here. The receipt
	// time is a fact; the display window is computed at projection.
	AnswerReceipts  map[string]AnswerReceipt `json:"answer_receipts,omitempty"`
	Dismissed       map[string]bool          `json:"dismissed"`
	ActionCancelled map[string]bool          `json:"action_cancelled"`
	Withdrawals     map[string]string        `json:"withdrawal_adoptions"`
	// RequestLabels are classifier opinions keyed by RequestLabelKey.
	RequestLabels map[string]RequestLabel `json:"request_labels,omitempty"`
	// PrunedIDs maps the id of each pruned message created at or after
	// PrunedBefore to its creation time; acquisition does not take these
	// messages again. A message created before PrunedBefore is not taken even
	// when it was never ingested (see prunedIDHorizon).
	PrunedIDs    map[string]time.Time `json:"pruned_ids,omitempty"`
	PrunedBefore time.Time            `json:"pruned_before,omitzero"`
	// RetiredEvidence maps the evidence hash of each pruned message to the
	// generation that pruned it. The file goes once neither the base snapshot
	// nor its backup can name the message.
	RetiredEvidence map[string]uint64 `json:"retired_evidence,omitempty"`
	// FactsDigest identifies the source facts and effective projection
	// configuration; its algorithm version guards old-marker compatibility.
	FactsDigest     string `json:"facts_digest,omitempty"`
	droppedMessages map[string]bool
	compactSpans    map[string]watchSpan
	watch           *watchIndex
	bodyless        bool
	layout          watchLayout
	changedMessages map[string]bool
	sharedTasks     bool
	// newBase asks the next publication for a new base and a sweep of unnamed evidence.
	newBase     bool
	labelKey    []byte
	publication publicationIdentity
	evidence    *messageSource
}

// ReleaseMessageBodies transfers a verified snapshot to the watch between
// passes. The caller owns its message map. Display reads open the evidence
// for the selected messages using the normal view verification path.
func (s *Snapshot) ReleaseMessageBodies() {
	if s.bodyless {
		return
	}
	for k, m := range s.Messages {
		if m.Body != "" {
			m.ReleaseBody()
			s.Messages[k] = m
		}
	}
	s.bodyless = true
}

// ReleaseBody drops the decoded copy when the canonical evidence is retained.
// Publication still verifies the hash and derives metadata from that evidence.
func (m *Message) ReleaseBody() {
	if m.Body != "" {
		m.Body = ""
		m.bodyReleased = true
	}
}

type Task struct {
	Inferred         bool              `json:"inferred,omitempty"`
	ModelAttachments []ModelAttachment `json:"model_attachments,omitempty"`
	ID               string            `json:"id"`
	Title            string            `json:"title"`
	Authority        string            `json:"authority"`
	Fact             Item              `json:"-"`
	OwnerFact        Item              `json:"owner_fact,omitzero"`
	RedirectTo       string            `json:"redirect_to,omitempty"`
	AdmissionAnchors []string          `json:"admission_anchors,omitempty"`
	Aliases          []string          `json:"aliases"`
	Attachments      []string          `json:"attachments"`
	Cancelled        bool              `json:"owner_cancelled"`
	ObservedAt       time.Time         `json:"-"`
	SourceMissing    bool              `json:"-"`
}

// Message is one exact exported message, scoped to its source root.
type MessageCopy struct {
	Root    string   `json:"root"`
	Session string   `json:"session"`
	Agents  []string `json:"agents"`
}

// AnswerReceipt is the asker's drained-receipt evidence for one owner answer.
type AnswerReceipt struct {
	Asker  string    `json:"asker"`
	ReadAt time.Time `json:"read_at"`
}

type Message struct {
	bodyReleased bool          // Only a verified reference can stand in for the original nonempty body.
	Namespace    string        `json:"namespace"`
	Copies       []MessageCopy `json:"observed_copies"`
	Key          string        `json:"key"`
	Root         string        `json:"root"`
	Session      string        `json:"session"`
	ID           string        `json:"id"`
	Thread       string        `json:"thread"`
	From         string        `json:"from"`
	To           []string      `json:"to"`
	Subject      string        `json:"subject"`
	Kind         string        `json:"kind"`
	Body         string        `json:"body,omitempty"`
	// Derived is pure computation from the admitted immutable record,
	// saved additively next to it. Nil means a legacy record; that exact
	// record's evidence derives the value once within its current view.
	Derived      *MessageDerived `json:"derived,omitempty"`
	Priority     string          `json:"priority,omitempty"`
	ReplyBy      string          `json:"reply_by,omitempty"`
	NewsBy       string          `json:"news_by,omitempty"`
	Labels       []string        `json:"labels,omitempty"`
	Refs         []string        `json:"refs,omitempty"`
	ReplyTo      string          `json:"reply_to,omitempty"`
	ReplyProject string          `json:"reply_project,omitempty"`
	FromProject  string          `json:"from_project,omitempty"`
	Context      map[string]any  `json:"context,omitempty"`
	// Notify is the message's delivery intent, wake or passive; empty is
	// the wake default.
	Notify string `json:"notify,omitempty"`
	// ContextError records the first repeated context key the message's raw
	// frontmatter held, empty when none; see thread.Entry.ContextError.
	ContextError string `json:"context_error,omitempty"`
	Created      string `json:"created"`
	EvidenceHash string `json:"evidence_hash"`
}

// Acquisition is fetched without a store lock. Commit reloads the current
// generation so an owner correction made during acquisition is retained.
type Acquisition struct {
	ProjectID string
	// ModelObservations persists native evidence in the private Snapshot only.
	ModelObservations []usage.ModelObservation `json:"-"`
	// ModelUses is what this pass read; the commit adds it to the held uses.
	ModelUses usage.ModelUses `json:"-"`
	// NotifierHandle is the observer handle a watch sends floor notices
	// from; empty when this run sends none. It is stored so projections
	// keep the seat off the Floor.
	NotifierHandle string
	Input          Input
	Usage          *UsageView
	// UsageState is "off" when this acquisition's configuration turns the
	// usage read off; see Snapshot.UsageState.
	UsageState     string
	Messages       []Message
	Observed       *ObservedHistory `json:"-"`
	AnswerReceipts map[string]AnswerReceipt
	Evidence       [][]byte
	// Machine goes to the pass stamp, not to the snapshot or its facts digest.
	Machine MachineLoad
}

func canonicalRootPath(path string) (string, error) {
	if path == "" {
		return "", errors.New("empty root path")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return filepath.Abs(real)
}

func NewStore(base, identity, hostID string) (Store, error) {
	if base == "" || identity == "" || hostID == "" {
		return Store{}, errors.New("AMQ canonical base_root and base_root_id are required")
	}
	absolute, err := filepath.Abs(base)
	if err != nil {
		return Store{}, err
	}
	real, err := canonicalRootPath(base)
	if err != nil {
		return Store{}, err
	}
	key, keyPath, keyInfo, err := loadBoardLabelKeyIdentity()
	if err != nil {
		return Store{}, err
	}
	return Store{
		Dir:            filepath.Join(real, "extensions", "board"),
		BaseRoot:       real,
		BaseRootID:     identity,
		HostID:         hostID,
		labelKey:       key,
		labelKeyPath:   keyPath,
		labelKeyInfo:   keyInfo,
		evidenceBudget: &evidenceBudget{},
		baseRootInput:  absolute,
	}, nil
}

// LabelEnv binds source-side public path references to this store's identity.
func (s Store) LabelEnv(env Env) Env {
	env.LabelKey = s.labelKey
	return env
}

func (s Store) validateBoardLabelKey() error {
	if s.labelKeyInfo == nil {
		return nil
	}
	info, err := os.Lstat(s.labelKeyPath)
	if err != nil {
		return fmt.Errorf("board label key %s is unavailable while the board is running: %w; restart amq-board with one stable key", s.labelKeyPath, err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || !validBoardLabelKeyMode(info.Mode()) || info.Size() != int64(boardLabelKeySize) || !os.SameFile(s.labelKeyInfo, info) {
		return fmt.Errorf("board label key %s changed while the board was running; restart amq-board with one stable key", s.labelKeyPath)
	}
	current, err := os.ReadFile(s.labelKeyPath)
	if err != nil {
		return fmt.Errorf("board label key %s is unavailable while the board is running: %w; restart amq-board with one stable key", s.labelKeyPath, err)
	}
	if !bytes.Equal(current, s.labelKey) {
		return fmt.Errorf("board label key %s changed while the board was running; restart amq-board with one stable key", s.labelKeyPath)
	}
	return nil
}

func randomID(prefix string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b[:]), nil
}

func (s Store) Init(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := s.validateIdentity(ctx); err != nil {
		return err
	}
	parent := filepath.Dir(s.Dir)
	if info, err := os.Lstat(parent); err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return errors.New("unsafe board extension parent")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	// An existing directory includes interrupted initialization. Never replace it.
	if err := os.Mkdir(s.Dir, 0o700); err != nil {
		return fmt.Errorf("board initialization refused; existing or interrupted store needs recovery: %w", err)
	}
	if err := fsq.SyncDir(parent); err != nil {
		return err
	}
	return s.withCommitLock(ctx, func() error {
		project, err := randomID("project-")
		if err != nil {
			return err
		}

		state := Snapshot{Facts: map[string]AliasFact{}, Schema: SnapshotSchema, BaseRoot: s.BaseRoot, BaseRootID: s.BaseRootID, baseRootInput: s.baseRootInput, ProjectID: project, HostID: s.HostID, Tasks: map[string]Task{}, Anchors: map[string]string{}, Aliases: map[string]string{}, Messages: map[string]Message{}, Dismissed: map[string]bool{}, ActionCancelled: map[string]bool{}, Withdrawals: map[string]string{}}
		return s.publish(&state, document{})
	})
}

func readBounded(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("unsafe board file: %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > limit {
		return nil, fmt.Errorf("invalid or oversized board file: %s", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errors.New("board snapshot bound exceeded")
	}
	return b, nil
}

// ErrBoardDirectoryMissing reports a project that has no board folder.
var ErrBoardDirectoryMissing = errors.New("board directory missing; recovery required (if this project never had a board, run `amq-board sync --init`)")

func (s Store) safeDirectory() error {
	for _, dir := range []string{filepath.Dir(s.Dir), s.Dir} {
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return ErrBoardDirectoryMissing
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("board directory missing or unsafe; recovery required")
		}
	}
	if info, err := os.Lstat(filepath.Join(s.Dir, "writer.lock")); err == nil && !info.Mode().IsRegular() {
		return errors.New("board writer lock unsafe")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (s Store) Read() (Snapshot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.ReadContext(ctx)
}

// ReadContext returns the published state. It takes the publish lock
// (writer.lock, SHARED) only to read the published bytes into memory, then
// releases and parses them. Writers hold writer.lock EXCLUSIVE only around
// the byte swap and commit.lock (exclusive) for their whole update, so a
// reader waits only for a swap, never for source reads, evidence hashing or
// diffing. The bytes it reads are one committed pair: a writer holds the
// exclusive publish lock across the swap, so no reader sees a new base with
// an old journal or the reverse. Every mixed-version pairing stays safe
// because a 0.176.0 binary takes writer.lock exclusive for its whole update,
// which includes the swap this change narrowed to a window inside it.
func (s Store) ReadContext(ctx context.Context) (Snapshot, error) {
	return s.ReadPublication(ctx, Snapshot{})
}

// ReadPublication retains a verified publication for writers and notices.
func (s Store) ReadPublication(ctx context.Context, held Snapshot) (Snapshot, error) {
	return s.readPublication(ctx, held, true)
}

// ReadView is a view's bounded read: it verifies the published identity,
// derives only values used by its output, and verifies bodies it emits.
func (s Store) ReadView(ctx context.Context) (Snapshot, error) {
	return s.readPublication(ctx, Snapshot{}, false)
}

// ReadHeldView reuses a full verified publication when it is still current.
// A bodyless watch snapshot needs one full read to hydrate its messages; the
// caller must compare generations before using that read and can retain the
// returned full view for the next pass.
func (s Store) ReadHeldView(ctx context.Context, held Snapshot) (Snapshot, error) {
	if held.bodyless {
		return s.readPublication(ctx, Snapshot{}, false)
	}
	return s.readPublication(ctx, held, false)
}

func (s Store) readPublication(ctx context.Context, held Snapshot, verify bool) (state Snapshot, err error) {
	defer func() { state = publicErrorSnapshot(state) }()
	if err := s.validateBoardLabelKey(); err != nil {
		return Snapshot{}, err
	}
	if s.labelKey == nil {
		key, path, info, err := loadBoardLabelKeyIdentity()
		if err != nil {
			return Snapshot{}, err
		}
		s.labelKey, s.labelKeyPath, s.labelKeyInfo = key, path, info
	}
	if err := s.validateIdentity(ctx); err != nil {
		if stopped := readContextError(ctx, "checking the board identity"); stopped != nil {
			return Snapshot{}, stopped
		}
		return Snapshot{}, err
	}
	if err := s.safeDirectory(); err != nil {
		return Snapshot{}, err
	}
	var raw rawPublication
	var content publicationContent
	var reused bool
	err = lock.WithSharedFileLockUntil(filepath.Join(s.Dir, "writer.lock"), func() bool { return ctx.Err() != nil }, func() error {
		if err := s.validateIdentity(ctx); err != nil {
			return err
		}
		if held.Generation != 0 && (held.evidence == nil || !verify) {
			current, err := s.pendingContent()
			if err != nil {
				return err
			}
			if s.matchesPublication(held, current) {
				reused = true
				return nil
			}
		}
		var err error
		raw, err = s.readPendingPublication()
		if err != nil {
			return err
		}
		content = raw.content()
		return nil
	})
	if err != nil {
		if err := readContextError(ctx, "copying the published snapshot under the writer lock"); err != nil {
			return Snapshot{}, err
		}
		return Snapshot{}, err
	}
	if err := readContextError(ctx, "copying the published snapshot under the writer lock"); err != nil {
		return Snapshot{}, err
	}
	if reused {
		if !verify && (held.bodyless || held.evidence != nil) {
			var publicKeys map[string]string
			if held.evidence != nil {
				publicKeys = held.evidence.publicKeys
			}
			if publicKeys == nil {
				publicKeys = publicMessageKeyIndex(held.Messages, s.labelKey)
			}
			held.evidence = newMessageSource(ctx, s)
			held.evidence.publicKeys = publicKeys
		}
		s.attachOwnerInstructions(&held)
		return held, nil
	}
	doc, err := raw.document(content, false)
	if err != nil {
		return Snapshot{}, fmt.Errorf("board snapshot recovery required: %w", err)
	}
	if err := s.validatePublicationBase(doc.base); err != nil {
		return Snapshot{}, err
	}
	if err := readContextError(ctx, "replaying the publication journal"); err != nil {
		return Snapshot{}, err
	}
	return s.readParsed(ctx, doc, nil, verify)
}

func validateJournalProject(record journalRecord, project string) error {
	if project == "" {
		return nil
	}
	for _, op := range record.Ops {
		if len(op.Path) != 1 || !strings.EqualFold(op.Path[0], "project_id") {
			continue
		}
		var value string
		if op.Delete || json.Unmarshal(op.Value, &value) != nil || value != project {
			return fmt.Errorf("%w: journal generation %d changes the pinned project", ErrProjectChanged, record.Generation)
		}
	}
	return nil
}

// document is the published state as readers reconstruct it: the base
// snapshot with the journal replayed over it.
// watchLayout describes the canonical encoding last written by this process.
// A loaded legacy or externally replaced snapshot uses the full write path.
type watchLayout struct {
	canonical               bool
	base                    publicationHeader
	baseBytes, journalBytes int64
	encodedSize             int
}

type document struct {
	baseFile string
	baseHash [sha256.Size]byte

	record       *io.SectionReader
	encodedSize  int
	state        Snapshot
	reuseState   bool
	data         []byte
	base         publicationHeader
	content      publicationContent
	baseBytes    int64
	journalBytes int64
	// generation is the effective published generation: the last journal
	// record's, or the base's when the journal is empty or absent.
	generation uint64
}

func (raw rawPublication) document(content publicationContent, needData bool) (document, error) {
	return raw.documentRecovery(content, needData, "")
}

// documentRecovery is document with an optional recovery-only project pin:
// while the existing loop unmarshals each record, any op that would set a
// different project ID, or delete it, fails with ErrProjectChanged before
// replay can collapse the foreign intermediate generation away. Ordinary
// reads pass no pin and behave exactly as before.
func (raw rawPublication) documentRecovery(content publicationContent, needData bool, project string) (document, error) {
	var records []journalRecord
	var lastGeneration uint64
	if raw.journal != nil {
		for rest := raw.journal; len(rest) > 0; {
			i := bytes.IndexByte(rest, '\n')
			if i < 0 {
				return document{}, errors.New("board journal ends in a partial record")
			}
			var r journalRecord
			if err := json.Unmarshal(rest[:i], &r); err != nil {
				return document{}, fmt.Errorf("board journal record unreadable: %w", err)
			}
			if err := validateJournalProject(r, project); err != nil {
				return document{}, err
			}
			records = append(records, r)
			lastGeneration = r.Generation
			rest = rest[i+1:]
		}
	}
	if raw.journal == nil || (!needData && len(records) == 0) {
		var state Snapshot
		if err := json.Unmarshal(raw.base, &state); err != nil {
			return document{}, err
		}
		head := publicationHeader{Schema: state.Schema, BaseRoot: state.BaseRoot, BaseRootID: state.BaseRootID, HostID: state.HostID, ProjectID: state.ProjectID, Generation: state.Generation}
		return document{
			state: state, reuseState: true, data: raw.base, base: head, content: content, generation: head.Generation,
			baseBytes: int64(len(raw.base)), journalBytes: int64(len(raw.journal)),
		}, nil
	}
	if !needData {
		head, state, fallback, err := replayJournalSnapshot(raw.base, records, snapshotLimit)
		if err != nil {
			return document{}, err
		}
		if !fallback {
			return document{
				state: state, reuseState: true, base: head, content: content, generation: lastGeneration,
				baseBytes: int64(len(raw.base)), journalBytes: int64(len(raw.journal)),
			}, nil
		}
	}
	var head publicationHeader
	if err := json.Unmarshal(raw.base, &head); err != nil {
		return document{}, err
	}
	doc := document{
		data: raw.base, base: head, content: content, generation: head.Generation,
		baseBytes: int64(len(raw.base)), journalBytes: int64(len(raw.journal)),
	}
	if len(records) > 0 {
		doc.generation = lastGeneration
	}
	var err error
	if doc.data, err = replayJournal(raw.base, head.Generation, records); err != nil {
		return document{}, err
	}
	if len(doc.data) > snapshotLimit {
		return document{}, errors.New("board snapshot bound exceeded")
	}
	if !needData && head.Schema != legacySnapshotSchema {
		if err := json.Unmarshal(doc.data, &doc.state); err != nil {
			return document{}, err
		}
		doc.reuseState = true
		doc.data = nil
	}
	return doc, nil
}

func readContextError(ctx context.Context, step string) error {
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("board read timed out while %s: %w; run the command again", step, err)
		}
		return fmt.Errorf("board read canceled while %s: %w", step, err)
	}
	return nil
}

// readUnlocked reads and fully verifies the published state, including the
// evidence walk. Callers hold the commit or publish lock as appropriate.
func (s Store) readUnlocked(ctx context.Context) (Snapshot, document, error) {
	return s.readForUpdate(ctx, Snapshot{})
}

// acquisitionCopy isolates the maps changed by a normal source commit.
func (s Snapshot) acquisitionCopy() Snapshot {
	s.AwayPeriods = slices.Clone(s.AwayPeriods)
	s.Messages = maps.Clone(s.Messages)
	s.Observations = maps.Clone(s.Observations)
	// Mail-only watch passes reuse the already hydrated tasks. Copy both
	// maps together before a source change can affect either generation.
	s.sharedTasks = true
	if s.watch == nil {
		s.ownTaskFacts()
	}
	s.Anchors = maps.Clone(s.Anchors)
	s.Aliases = maps.Clone(s.Aliases)
	s.RetiredEvidence = maps.Clone(s.RetiredEvidence)
	s.PrunedIDs = maps.Clone(s.PrunedIDs)
	s.Dismissed = maps.Clone(s.Dismissed)
	s.ActionCancelled = maps.Clone(s.ActionCancelled)
	s.RequestLabels = maps.Clone(s.RequestLabels)
	s.changedMessages = make(map[string]bool)
	s.bodyless = false
	return s
}

func (s *Snapshot) ownTaskFacts() {
	if s.sharedTasks {
		s.Tasks = maps.Clone(s.Tasks)
		s.Facts = maps.Clone(s.Facts)
		s.sharedTasks = false
	}
}

func (s Store) readForUpdate(ctx context.Context, held Snapshot) (Snapshot, document, error) {
	if held.watch != nil {
		content, err := s.pendingContent()
		if err != nil {
			return Snapshot{}, document{}, err
		}
		if !s.matchesPublication(held, content) {
			return Snapshot{}, document{}, errPublishedConcurrently
		}

		l := held.layout
		state := held.acquisitionCopy()
		state.Messages = make(map[string]Message)
		state.Observations = make(map[string]MessageObservation)
		return state, document{base: l.base, content: content, generation: held.Generation, baseBytes: l.baseBytes, journalBytes: l.journalBytes}, nil
	}
	if held.bodyless && held.evidence == nil && held.layout.encodedSize > 0 && len(held.Messages) > 0 && len(held.Observations) > 0 && len(held.RetiredEvidence) == 0 && !held.newBase {
		content, err := s.pendingContent()
		if err != nil {
			return Snapshot{}, document{}, err
		}
		if s.matchesPublication(held, content) {
			l := held.layout
			return held.acquisitionCopy(), document{base: l.base, content: content, generation: held.Generation, baseBytes: l.baseBytes, journalBytes: l.journalBytes}, nil
		}
	}
	if err := s.safeDirectory(); err != nil {
		return Snapshot{}, document{}, err
	}
	doc, err := s.readPendingDocument()
	if err != nil {
		return Snapshot{}, document{}, err
	}
	var verified map[string]Message
	if s.matchesPublication(held, doc.content) && held.evidence == nil {
		verified = held.Messages
	}
	state, err := s.readParsed(ctx, doc, verified, true)
	return state, doc, err
}

func (s Store) readPendingDocument() (document, error) {
	raw, err := s.readPendingPublication()
	if err != nil {
		return document{}, err
	}
	doc, err := raw.document(raw.content(), true)
	if err != nil {
		return document{}, fmt.Errorf("board snapshot recovery required: %w", err)
	}
	return doc, nil
}

// readParsed decodes and validates the document a reader already holds.
// The caller supplies the publication lock and verification policy.
func (s Store) readParsed(ctx context.Context, doc document, verified map[string]Message, verify bool) (Snapshot, error) {
	state := doc.state
	if err := s.safeDirectory(); err != nil {
		return state, err
	}
	if !doc.reuseState {
		state = Snapshot{}
		if err := json.Unmarshal(doc.data, &state); err != nil {
			return state, fmt.Errorf("board snapshot recovery required: %w", err)
		}
	}
	state.labelKey = s.labelKey
	if err := readContextError(ctx, "decoding the published snapshot"); err != nil {
		return state, err
	}
	if state.Schema == legacySnapshotSchema {
		if err := state.migrateLegacy(doc.data); err != nil {
			return state, err
		}
	}
	if state.Schema == v2SnapshotSchema {
		state.Schema = SnapshotSchema
	}
	if err := s.validateSnapshot(&state, doc.generation); err != nil {
		return state, err
	}
	if verify {
		if err := s.verifyMessages(ctx, &state, verified); err != nil {
			return state, err
		}
	} else {
		state.evidence = newMessageSource(ctx, s)
		state.evidence.publicKeys = publicMessageKeyIndex(state.Messages, s.labelKey)
	}
	if err := s.validateBindings(ctx, state); err != nil {
		return state, err
	}
	state.publication = publicationIdentity{content: doc.content, generation: state.Generation, directory: s.Dir}
	s.attachOwnerInstructions(&state)
	return state, readContextError(ctx, "validating the published snapshot")
}

func (s Store) validateSnapshot(state *Snapshot, generation uint64) error {
	if state.Schema != SnapshotSchema || state.BaseRoot != s.BaseRoot || !fsq.SamePersistedTreeIdentity(state.BaseRootID, s.BaseRootID) || state.ProjectID == "" || state.HostID != s.HostID || state.Generation == 0 || state.Generation != generation || state.Tasks == nil || state.Anchors == nil || state.Aliases == nil || (state.Messages == nil && state.watch == nil) || state.Dismissed == nil || state.ActionCancelled == nil || state.Withdrawals == nil || state.Facts == nil {
		return errors.New("board identity or state invalid; recovery required")
	}
	// A reboot can renumber the base root's device; the next publish records
	// the current token.
	state.BaseRootID = s.BaseRootID
	state.baseRootInput = s.baseRootInput
	if s.ProjectID != "" && state.ProjectID != s.ProjectID {
		return ErrProjectChanged
	}
	if state.ClaudeLists == nil {
		state.ClaudeLists = map[string]ClaudeListBinding{}
	}
	for key, binding := range state.ClaudeLists {
		if key != ClaudeListKey(binding.Home, binding.List) || binding.Revision == "" {
			return errors.New("claude list binding invalid; recovery required")
		}
	}
	for anchor, id := range state.Anchors {
		if _, ok := state.Tasks[id]; !ok || anchor == "" {
			return errors.New("board admission identity invalid; recovery required")
		}
	}
	for alias, id := range state.Aliases {
		if _, ok := state.Tasks[id]; !ok || alias == "" {
			return errors.New("board alias identity invalid; recovery required")
		}
	}
	for id, task := range state.Tasks {
		if task.ID != id || task.Title == "" || task.Authority == "" {
			return errors.New("board task identity invalid; recovery required")
		}
		for _, key := range task.Attachments {
			if _, ok := state.HistoryMeta(key); !ok {
				return errors.New("board attachment missing; recovery required")
			}
		}
	}
	if len(state.Messages) > 0 || (state.watch != nil && state.watch.messageCount > 0) {
		info, err := os.Lstat(filepath.Join(s.Dir, "evidence"))
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("board evidence directory missing or unsafe; recovery required")
		}
	}
	for key, msg := range state.Messages {
		if key != msg.Key || msg.ID == "" || msg.Root == "" {
			return errors.New("board message identity invalid; recovery required")
		}
	}
	for key, label := range state.RequestLabels {
		if key != RequestLabelKey(label.MessageKey, label.EvidenceDigest, label.Classifier) {
			return errors.New("board request label identity invalid; recovery required")
		}
	}
	if err := state.validateIdentityRecords(); err != nil {
		return err
	}
	state.hydrateAuthorities()
	return nil
}

func (s Store) validateWatchState(ctx context.Context, state *Snapshot, doc document) error {
	if err := s.validateSnapshot(state, doc.generation); err != nil {
		return err
	}
	state.publication = publicationIdentity{content: doc.content, generation: state.Generation, directory: s.Dir}
	if err := s.validateBindings(ctx, *state); err != nil {
		return err
	}
	return readContextError(ctx, "validating the published snapshot")
}

// A retained watch row has already passed envelope verification. A legacy
// model quote additionally requires the evidence bytes at its exact offsets.
func (s Store) validateBindings(ctx context.Context, state Snapshot) error {
	if state.evidence != nil {
		return state.validateModelBindings()
	}
	// Quote validation needs the body of each attached message only.
	if state.watch != nil {
		selected := state
		selected.Messages = make(map[string]Message)
		for _, task := range state.Tasks {
			for _, binding := range task.ModelAttachments {
				key := binding.Unit.MessageKey
				if _, ok := selected.Messages[key]; ok {
					continue
				}
				full, err := state.HistoryLoad(ctx, key)
				if err != nil {
					return err
				}
				selected.Messages[key] = full
			}
		}
		return selected.validateModelBindings()
	}
	for _, task := range state.Tasks {
		for _, binding := range task.ModelAttachments {
			key := binding.Unit.MessageKey
			msg, ok := state.Messages[key]
			if !ok || !msg.bodyReleased {
				continue
			}
			full, err := s.verifyMessage(ctx, state.Messages, key, nil)
			if err != nil {
				return err
			}
			state.Messages[key] = full
		}
	}
	return state.validateModelBindings()
}

func (s Store) update(ctx context.Context, change func(*Snapshot) error) error {
	// Same retry contract as CommitState: after an interleaved old-version
	// writer publishes once, this update replays on the new state.
	_, err := s.updateState(ctx, Snapshot{}, nil, change)
	if errors.Is(err, errPublishedConcurrently) {
		_, err = s.updateState(ctx, Snapshot{}, nil, change)
	}
	return err
}

// updateState returns the snapshot it published.
func (s Store) updateState(ctx context.Context, held Snapshot, fresh *passFreshness, change func(*Snapshot) error) (published Snapshot, err error) {
	if ctx.Err() != nil {
		return published, ctx.Err()
	}
	if err := s.safeDirectory(); err != nil {
		return published, err
	}
	err = s.withCommitLock(ctx, func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := s.validateIdentity(ctx); err != nil {
			return err
		}
		state, doc, err := s.readForUpdate(ctx, held)
		if err != nil {
			return err
		}
		var verified map[string]Message
		if state.changedMessages == nil {
			verified = maps.Clone(state.Messages)
		}
		if err = change(&state); err != nil {
			return err
		}
		if err = state.retainAwayPeriods(ctx, time.Now().UTC()); err != nil {
			return err
		}
		if err = state.validateIdentityRecords(); err != nil {
			return err
		}
		if !state.sharedTasks {
			state.hydrateAuthorities()
		}
		state.sharedTasks = false
		if state.changedMessages != nil {
			var buffer []byte
			for key := range state.changedMessages {
				row, ok := state.Messages[key]
				if !ok {
					continue
				}
				var m Message
				if state.watch != nil {
					m, err = s.verifyWatchRow(ctx, row, &buffer)
					m.ReleaseBody()
				} else {
					m, err = s.verifyMessage(ctx, state.Messages, key, nil)
				}
				if err != nil {
					return err
				}
				state.Messages[key] = m
			}
		} else if err = s.verifyMessages(ctx, &state, verified); err != nil {
			return err
		}
		if err = s.validateBindings(ctx, state); err != nil {
			return err
		}
		state.Generation++
		state.PublishedAt = time.Now().UTC()
		var data []byte
		if state.watch != nil {
			if err := s.publishWatchChange(ctx, held, &state, doc, fresh); err != nil {
				return err
			}
			published = state
			return nil
		}
		if state.changedMessages != nil {
			if !state.newBase && len(state.RetiredEvidence) == 0 {
				release, err := s.stageAcquisition(ctx, held, state, &doc)
				if err != nil {
					return err
				}
				defer release()
			}
			if doc.record == nil || doc.encodedSize > snapshotLimit-snapshotReserve || doc.journalBytes+doc.record.Size() > doc.baseBytes/4 {
				full, err := s.readPendingDocument()
				if err != nil {
					return err
				}
				if full.content != doc.content {
					return errPublishedConcurrently
				}
				doc = full
			}
			state.changedMessages = nil
		}
		if doc.record == nil {
			data, err = snapshotBytes(&state)
		}
		if err != nil {
			return err
		}
		// Completed owner-send records have their own age-based cleanup.
		// Snapshot or evidence history size must not hold them indefinitely.
		s.pruneOwnerActions(state.PublishedAt)
		if len(data) > snapshotLimit-snapshotReserve && state.pruneHistory(len(data)-pruneTarget, nil) {
			if data, err = snapshotBytes(&state); err != nil {
				return err
			}
		}
		if len(data) > snapshotLimit-snapshotReserve {
			prior, doc, err := s.readUnlocked(ctx)
			if err != nil {
				return err
			}
			markCapacity(&prior, "board-capacity", errSnapshotBound.Error())
			if err = s.publish(&prior, doc); err != nil {
				return err
			}
			return errSnapshotBound
		}
		if err := s.writeAndStamp(&state, data, doc, fresh); err != nil {
			return err
		}
		published = state
		return nil
	})
	return published, err
}

// withCommitLock runs fn holding the commit lock (commit.lock, EXCLUSIVE).
// New binaries serialize their whole update on it: source reads, evidence
// staging checks, diff and fsync stay outside every reader's way. The
// publish lock (writer.lock) is taken EXCLUSIVE only inside write, around
// the byte swap. A 0.176.0 binary takes writer.lock exclusive for its whole
// update, which strictly contains this swap window, so every old-new pair
// still excludes: old writer vs new reader (shared) and old writer vs new
// writer (commit lock held by the new writer while it needs the publish
// lock) are safe, and the only contention a reader waits on is a swap.
func (s Store) withCommitLock(ctx context.Context, fn func() error) error {
	return lock.WithExclusiveFileLockUntil(filepath.Join(s.Dir, "commit.lock"), func() bool { return ctx.Err() != nil }, fn)
}

// withPublishSwap runs fn holding the publish lock (writer.lock, EXCLUSIVE).
// It wraps only the byte swap of a publication; readers hold writer.lock
// SHARED while they copy the published bytes, so a reader that overlaps this
// window waits for it and reads one committed pair.
func (s Store) withPublishSwap(ctx context.Context, fn func() error) error {
	return lock.WithExclusiveFileLockUntil(filepath.Join(s.Dir, "writer.lock"), func() bool { return ctx.Err() != nil }, fn)
}

// stamp gives state its next generation and publication time and returns
// the bytes that publish it.
func stamp(state *Snapshot) ([]byte, error) {
	state.Generation++
	state.PublishedAt = time.Now().UTC()
	return snapshotBytes(state)
}

// publish writes state as the generation after prev, the document it was
// read from; an empty prev starts a new base.
func (s Store) publish(state *Snapshot, prev document) error {
	data, err := stamp(state)
	if err != nil {
		return err
	}
	return s.write(state, data, prev)
}

// write publishes data, the encoding of state, as the generation after prev.
// It appends the leaf changes from prev to the journal, or writes a new base
// when prev is none or an older schema, when the journal would pass a quarter
// of the base, or while pruned evidence waits to be removed. A new base keeps
// the old base and its journal as the recovery copy (keepBackup) without
// moving them, and journal.jsonl goes only after the new base is durable, so
// at every crash point snapshot.json with journal.jsonl, or the new base
// alone, is the last published generation. The write-pending marker names
// which publication was interrupted.
//
// The swap revalidates the published document against prev under the publish
// lock: a 0.176.0 writer holds writer.lock for its whole update, so it can
// publish between this writer's commit-lock read and this swap. Revalidating
// here keeps such an interleaving from reverting the other writer's change.
func (s Store) write(state *Snapshot, data []byte, prev document) error {
	return s.writeAndStamp(state, data, prev, nil)
}

func (s Store) writeAndStamp(state *Snapshot, data []byte, prev document, fresh *passFreshness) error {
	// Owner state is optional for a new generation. Its generation check
	// already keeps older rows off this publication.
	_ = s.publishOwnerInstructions(state)
	if len(data) > snapshotLimit {
		return errors.New("board snapshot reached 64 MiB; ingestion stopped, existing state preserved")
	}
	compact := prev.baseFile != "" || prev.generation == 0 || prev.base.Schema != SnapshotSchema || len(state.RetiredEvidence) > 0 || state.newBase
	record := prev.record
	if !compact && record == nil {
		ops, err := diffRaw(prev.data, data, nil, nil)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(journalRecord{Generation: state.Generation, Ops: ops})
		if err != nil {
			return err
		}
		raw = append(raw, '\n')
		record = io.NewSectionReader(bytes.NewReader(raw), 0, int64(len(raw)))
		compact = prev.journalBytes+record.Size() > prev.baseBytes/4
	}
	// A retired hash is stamped with the generation that first publishes it.
	// Retired evidence the old base no longer names goes with this base: the
	// old base becomes the backup, so no kept generation names it.
	changed := false
	for hash, gen := range state.RetiredEvidence {
		if gen == 0 {
			state.RetiredEvidence[hash] = state.Generation
			changed = true
		} else if prev.data != nil && gen <= prev.base.Generation {
			delete(state.RetiredEvidence, hash)
			changed = true
		}
	}
	if changed {
		var err error
		if data, err = snapshotBytes(state); err != nil {
			return err
		}
	}
	// The swap runs under the publish lock (writer.lock, EXCLUSIVE): readers
	// take it SHARED only for this span, so every reader sees one committed
	// pair of published bytes.
	var recordBytes int64
	if record != nil {
		recordBytes = record.Size()
	}
	if compact {
		record = nil
	}
	var publishedContent publicationContent
	swapErr := s.withPublishSwap(context.Background(), func() error {
		// Revalidate before the first durable step: if the published document
		// moved past prev while this writer held only the commit lock, a swap
		// now would revert that publication. Fail closed and let the caller
		// retry from a fresh read. A first publication (empty prev) has
		// nothing to revert; its directory is create-exclusive to this store.
		var appended [sha256.Size]byte
		if prev.generation != 0 {
			var current publicationContent
			var err error
			current, appended, err = s.pendingAppend(record)
			if err != nil {
				return err
			}
			if current != prev.content {
				return errPublishedConcurrently
			}
		}
		// A durable marker makes an interrupted or uncertain rename fail closed on
		// the next writer. Readers never fall back to source reads or a backup.
		marker := "journal append pending\n"
		if compact {
			marker = fmt.Sprintf("new base pending: generation %d\n", state.Generation)
		}
		if _, err := s.writeFile("write-pending", []byte(marker), 0o600); err != nil {
			return err
		}
		if compact {
			if err := s.keepBackup(); err != nil {
				return err
			}
			if prev.baseFile != "" {
				if err := s.installWatchBase(prev); err != nil {
					return fmt.Errorf("board durability uncertain; stop writes and recover: %w", err)
				}
				publishedContent.base = prev.baseHash
			} else {
				base := append(data, '\n')
				if _, err := s.writeFile("snapshot.json", base, 0o600); err != nil {
					return fmt.Errorf("board durability uncertain; stop writes and recover: %w", err)
				}
				publishedContent = rawPublication{base: base}.content()
			}
			if err := os.Remove(filepath.Join(s.Dir, journalName)); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("board durability uncertain; stop writes and recover: %w", err)
			}
		} else {
			if err := s.appendJournal(record); err != nil {
				return fmt.Errorf("board durability uncertain; stop writes and recover: %w", err)
			}
			publishedContent = prev.content
			publishedContent.journal = appended
		}
		if err := fsq.SyncDir(s.Dir); err != nil {
			return err
		}
		if err := os.Remove(filepath.Join(s.Dir, "write-pending")); err != nil {
			return err
		}
		if err := fsq.SyncDir(s.Dir); err != nil {
			_, _ = s.writeFile("write-pending", []byte("durability uncertain\n"), 0o600)
			return fmt.Errorf("board durability uncertain; stop writes: %w", err)
		}
		if fresh != nil {
			// The publication is durable even if its stamp subsequently fails.
			// Preserve the committed state and report the stamp error separately.
			fresh.err = s.stampNewPublication(fresh.stamp(state.Generation))
		}
		return nil
	})
	if swapErr != nil {
		return swapErr
	}
	size := len(data)
	if prev.record != nil || prev.baseFile != "" {
		size = prev.encodedSize
	}
	state.layout = watchLayout{canonical: true, base: prev.base, baseBytes: prev.baseBytes, journalBytes: prev.journalBytes + recordBytes, encodedSize: size}
	if compact {
		state.layout.base = publicationHeader{Schema: state.Schema, Generation: state.Generation, BaseRoot: state.BaseRoot, BaseRootID: state.BaseRootID, HostID: state.HostID, ProjectID: state.ProjectID}
		state.layout.baseBytes = int64(size + 1)
		state.layout.journalBytes = 0
	}
	state.publication = publicationIdentity{content: publishedContent, generation: state.Generation, directory: s.Dir}
	if compact {
		// Leftover evidence is immutable and safe, so a crash or a failed
		// sweep only leaks it until the next new base.
		_ = s.sweepEvidence(state, prev)
	}
	return nil
}

// namedEvidence is the evidence file names a new base keeps: those state
// and the recovery copy (prev, the document the new base replaces) name, and
// the pending retirements.
func namedEvidence(state *Snapshot, prev document) (map[string]bool, error) {
	size := len(state.Messages)
	if state.watch != nil {
		size += state.watch.messageCount
	}
	named := make(map[string]bool, size)
	if state.watch != nil {
		// Compaction makes the previously held generation the recovery copy.
		for i := range len(state.watch.byKey) {
			n := uint32(i)
			row := state.watch.row(n)
			if row.hasHash {
				named[state.watch.rowHash(n, row)] = true
			}
		}
	}
	for _, m := range state.Messages {
		named[m.EvidenceHash] = true
	}
	for hash := range state.RetiredEvidence {
		named[hash] = true
	}
	if prev.data != nil {
		var backup struct {
			Messages map[string]struct {
				EvidenceHash string `json:"evidence_hash"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(prev.data, &backup); err != nil {
			return nil, err
		}
		for _, m := range backup.Messages {
			named[m.EvidenceHash] = true
		}
	}
	return named, nil
}

// holdsUnnamedEvidence reports whether the evidence directory holds bytes a
// new base would sweep: named by neither namedEvidence of the published
// state nor staged, the files this acquisition just wrote.
func (s Store) holdsUnnamedEvidence(ctx context.Context, staged map[string]bool, held Snapshot) (bool, error) {
	var named map[string]bool
	err := lock.WithExclusiveFileLockUntil(filepath.Join(s.Dir, "writer.lock"), func() bool { return ctx.Err() != nil }, func() error {
		if err := s.validateIdentity(ctx); err != nil {
			return err
		}
		if held.watch != nil {
			content, err := s.pendingContent()
			if err != nil {
				return err
			}
			if !s.matchesPublication(held, content) {
				return errPublishedConcurrently
			}
			named, err = namedEvidence(&held, document{})
			return err
		}
		state, doc, err := s.readUnlocked(ctx)
		if err != nil {
			return err
		}
		named, err = namedEvidence(&state, doc)
		return err
	})
	if err != nil {
		return false, err
	}
	return visitEvidence(filepath.Join(s.Dir, "evidence"), func(e os.DirEntry) (bool, error) {
		if namedEvidenceFile(named, e.Name()) || staged[e.Name()] || !e.Type().IsRegular() {
			return false, nil
		}
		info, err := e.Info()
		if os.IsNotExist(err) {
			return false, nil
		}
		return err == nil && info.Size() > 0, err
	})
}

func namedEvidenceFile(hashes map[string]bool, name string) bool {
	hash, ok := strings.CutSuffix(name, ".json")
	return ok && hashes[hash]
}

// Visit bounded directory batches. Stop as soon as a caller finds a match.
func visitEvidence(path string, visit func(os.DirEntry) (bool, error)) (bool, error) {
	dir, err := os.Open(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Close() }()
	for {
		entries, err := dir.ReadDir(128)
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		for _, e := range entries {
			if stop, err := visit(e); stop || err != nil {
				return stop, err
			}
		}
	}
}

// sweepEvidence removes every evidence file that the published state, the
// recovery copy (prev) and RetiredEvidence leave unnamed. It holds the
// evidence lock, so no staging measures the bound while it runs; evidence
// staged for a publication that has not happened yet goes too, and that
// publication's evidence check refuses it until it is staged again.
func (s Store) sweepEvidence(state *Snapshot, prev document) error {
	named, err := namedEvidence(state, prev)
	if err != nil {
		return err
	}
	dir := filepath.Join(s.Dir, "evidence")
	return lock.WithExclusiveFileLockUntil(filepath.Join(s.Dir, "evidence.lock"), func() bool { return false }, func() error {
		_, err := visitEvidence(dir, func(e os.DirEntry) (bool, error) {
			if !namedEvidenceFile(named, e.Name()) && e.Type().IsRegular() {
				if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !os.IsNotExist(err) {
					return false, err
				}
			}
			return false, nil
		})
		return err
	})
}

// backupJournalName replays over snapshot.backup.json to the generation
// before the current base.
const backupJournalName = "snapshot.backup.journal.jsonl"

// keepBackup makes the current base and its journal snapshot.backup.json and
// snapshot.backup.journal.jsonl, which replay to the current generation. It
// never moves or changes snapshot.json or journal.jsonl.
func (s Store) keepBackup() error {
	if _, err := os.Lstat(filepath.Join(s.Dir, "snapshot.json")); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	if err := s.linkBackup("snapshot.json", "snapshot.backup.json"); err != nil {
		return err
	}
	err := s.linkBackup(journalName, backupJournalName)
	if os.IsNotExist(err) {
		err = os.Remove(filepath.Join(s.Dir, backupJournalName))
		if os.IsNotExist(err) {
			return nil
		}
	}
	return err
}

// linkBackup makes backup hold the bytes of name, a hard link where the file
// system allows one and a durable copy otherwise. name is not changed.
func (s Store) linkBackup(name, backup string) error {
	source := filepath.Join(s.Dir, name)
	staged := filepath.Join(s.Dir, backup+".tmp")
	if err := os.Remove(staged); err != nil && !os.IsNotExist(err) {
		return err
	}
	err := os.Link(source, staged)
	if err == nil {
		// Renaming a link onto a link of the same file leaves staged behind.
		if err = os.Rename(staged, filepath.Join(s.Dir, backup)); err != nil {
			return err
		}
		if err = os.Remove(staged); os.IsNotExist(err) {
			return nil
		}
		return err
	} else if os.IsNotExist(err) {
		return err
	}
	data, err := readBounded(source, snapshotLimit)
	if err != nil {
		return err
	}
	_, err = s.writeFile(backup, data, 0o600)
	return err
}

func (s Store) appendJournal(record *io.SectionReader) error {
	f, err := os.OpenFile(filepath.Join(s.Dir, journalName), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if _, err = io.CopyN(f, record, record.Size()); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// saveEvidence writes the blobs that are new and returns the evidence file
// names it wrote.
func (s Store) saveEvidence(ctx context.Context, blobs [][]byte, pruned map[string]bool) (map[string]bool, error) {
	written := map[string]bool{}
	dir := filepath.Join(s.Dir, "evidence")
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return written, err
	}
	directory, err := os.Lstat(dir)
	if err != nil {
		return written, err
	}
	if !directory.IsDir() {
		return written, errors.New("unsafe board evidence directory")
	}
	// Copies of the Store share a budget. A literal Store still enforces the
	// same bound, with a budget local to this call.
	budget := s.evidenceBudget
	if budget == nil {
		budget = &evidenceBudget{}
	}
	budget.mu.Lock()
	defer budget.mu.Unlock()
	used := int64(-1)
	var files []fsq.StateFile
	queued := map[string]bool{}
	for i, b := range blobs {
		if ctx.Err() != nil {
			return written, ctx.Err()
		}
		if err := s.safeDirectory(); err != nil {
			return written, err
		}
		sum := sha256.Sum256(b)
		hash := hex.EncodeToString(sum[:])
		if pruned[hash] || queued[hash] {
			continue
		}
		queued[hash] = true
		name := hash + ".json"
		// The name is the content hash and a read re-hashes the file whenever it changes, so
		// an existing regular file of the same size holds this blob.
		if info, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			if !info.Mode().IsRegular() {
				return written, fmt.Errorf("unsafe board file: %s", filepath.Join(dir, name))
			}
			if info.Size() != int64(len(b)) {
				return written, errors.New("board evidence hash conflict")
			}
			continue
		} else if !os.IsNotExist(err) {
			return written, err
		}
		if used < 0 {
			if used, err = budget.measure(ctx, dir, directory); err != nil {
				return written, err
			}
		}
		if len(b) > snapshotLimit || used+int64(len(b)) > evidenceLimit {
			// The excess counts only blobs this batch would add: not on
			// disk, not pruned, not repeated.
			excess := used - evidenceLimit
			counted := map[string]bool{}
			for hash := range queued {
				counted[hash] = true
			}
			delete(counted, hash)
			for _, rest := range blobs[i:] {
				sum := sha256.Sum256(rest)
				h := hex.EncodeToString(sum[:])
				if pruned[h] || counted[h] {
					continue
				}
				counted[h] = true
				if _, err := os.Lstat(filepath.Join(dir, h+".json")); err == nil {
					continue
				}
				excess += int64(len(rest))
			}
			return written, evidenceBoundError{excess: excess}
		}
		files = append(files, fsq.StateFile{Name: filepath.Join(filepath.Base(s.Dir), "evidence", name), Data: b, Perm: 0o600})
		used += int64(len(b))
	}
	for len(files) > 0 {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		if err := s.safeDirectory(); err != nil {
			return written, err
		}
		if err := s.validateIdentity(ctx); err != nil {
			return written, err
		}
		chunk := files
		if len(chunk) > 1024 {
			chunk = chunk[:1024]
		}
		if err := fsq.WriteStateFiles(filepath.Dir(s.Dir), chunk); err != nil {
			return written, err
		}
		for _, file := range chunk {
			written[filepath.Base(file.Name)] = true
		}
		files = files[len(chunk):]
	}
	if len(written) == 0 {
		if err := fsq.SyncDir(dir); err != nil {
			return written, err
		}
	}
	if used >= 0 && s.evidenceBudget != nil {
		budget.remember(dir, directory, used)
	}
	return written, nil
}

func (s Store) Commit(ctx context.Context, a Acquisition) error {
	_, err := s.CommitState(ctx, a)
	return err
}

// CommitState publishes an acquisition and returns its committed snapshot.
func (s Store) CommitState(ctx context.Context, a Acquisition) (Snapshot, error) {
	return s.CommitStateFrom(ctx, a, Snapshot{})
}

// CommitStateFrom reuses previously verified evidence from the exact held
// publication. A different committed pair is read in full before updating.
func (s Store) CommitStateFrom(ctx context.Context, a Acquisition, held Snapshot) (Snapshot, error) {
	return s.commitStateFrom(ctx, a, held, nil)
}

// PublishPass stamps unchanged facts or publishes and stamps a new generation.
// A stamp failure after commit returns the generation that was published.
func (s Store) PublishPass(ctx context.Context, a Acquisition, held Snapshot, now func() time.Time) (Snapshot, error) {
	fresh := passFreshness{now: now, machine: a.Machine}
	state, err := s.commitStateFrom(ctx, a, held, &fresh)
	if err != nil {
		return Snapshot{}, err
	}
	return state, fresh.err
}

// PublishWatchPass transfers exclusive ownership of the history index to the
// new generation after the publication is durable. A refused pass preserves
// the caller's index. Only the serial watch scheduler uses this operation.
func (s Store) PublishWatchPass(ctx context.Context, a Acquisition, held Snapshot, now func() time.Time) (Snapshot, error) {
	fresh := passFreshness{now: now, machine: a.Machine}
	state, err := s.commitStateFrom(ctx, a, held, &fresh)
	if err == nil {
		err = fresh.err
	}
	if state.Generation != 0 && state.watch == nil {
		if indexErr := state.indexVerifiedHistory(); indexErr != nil {
			return Snapshot{}, indexErr
		}
	}
	// A watch without notifications has no first floor to consume these links.
	if a.NotifierHandle == "" && state.watch != nil {
		state.watch.cold.take()
	}
	return state, err
}

func (s Store) commitStateFrom(ctx context.Context, a Acquisition, held Snapshot, fresh *passFreshness) (Snapshot, error) {
	if err := s.validateBoardLabelKey(); err != nil {
		return Snapshot{}, err
	}
	if s.labelKey == nil {
		key, path, info, err := loadBoardLabelKeyIdentity()
		if err != nil {
			return Snapshot{}, err
		}
		s.labelKey, s.labelKeyPath, s.labelKeyInfo = key, path, info
	}
	if a.ProjectID == "" {
		return Snapshot{}, errors.New("acquisition requires the published project identity captured before source reads")
	}
	if s.ProjectID != "" && s.ProjectID != a.ProjectID {
		return Snapshot{}, ErrProjectChanged
	}
	s.ProjectID = a.ProjectID
	digest := a.factsMarker()
	notifierSame := a.NotifierHandle == "" || a.NotifierHandle == held.NotifierHandle
	// A held view's hold must end the quiet path: a partial pass with the
	// same facts as the pass before would otherwise never reach commit,
	// and the held figure would survive LimitsStaleAfter. Once the hold
	// expires, commit runs, mergePublishedUsage returns next, and the next
	// pass is quiet again. A hold the acquisition itself carries, or one on
	// figures newer than its own, has no newer read behind it, so its end
	// changes nothing.
	holdExpired := held.Usage != nil && !held.Usage.HeldSince.IsZero() &&
		(a.Usage == nil || !a.Usage.HeldSince.Equal(held.Usage.HeldSince) && !supersedes(held.Usage, a.Usage, a.Input.Now)) && a.Input.Now.Sub(held.Usage.HeldSince) > LimitsStaleAfter
	unconfiguredBeads := held.hasUnconfiguredBeadsNamespaces(a.Input.Results)
	lifecycleGained := HasInstructionLifecycleMessages(a.Messages) && !held.HasInstructionLifecycle(ctx)
	if fresh != nil && !lifecycleGained && held.ProjectID == a.ProjectID && held.FactsDigest == digest && notifierSame && held.Input.Version == a.Input.Version && !holdExpired && !unconfiguredBeads {
		// Instruction rows are outside the facts digest, so a quiet pass
		// still refreshes the owner state of the held generation.
		// A failed owner-state write leaves the rows unavailable; it must not
		// stop the freshness stamp below.
		_ = s.publishOwnerInstructions(&Snapshot{Generation: held.Generation, Input: Input{Results: a.Input.Results}})
		if err := s.writeFreshness(held, fresh.stamp(held.Generation)); err != nil {
			return Snapshot{}, err
		}
		held.labelKey = s.labelKey
		return held, nil
	}
	// The observer handle rides the main update, after the project-identity
	// check: a commit refused for another project must not store it, and the
	// separate update it once had made every commit publish twice. Views
	// fold it out of the seats on every projection, and the value may change
	// across restarts of the same store.
	state, err := s.commit(ctx, a, held, digest, fresh)
	if errors.Is(err, errEvidenceSwept) || errors.Is(err, errPublishedConcurrently) {
		state, err = s.commit(ctx, a, held, digest, fresh)
	}
	if errors.Is(err, errPublishedConcurrently) {
		return Snapshot{}, errors.New("another writer published during this commit; run the command again")
	}
	state.labelKey = s.labelKey
	return state, err
}

func (s Store) commit(ctx context.Context, a Acquisition, held Snapshot, digest string, fresh *passFreshness) (Snapshot, error) {
	staged, stageErr := s.stageEvidence(ctx, a.Evidence, a.Messages, held)
	if errors.Is(stageErr, errEvidenceBound) {
		// A new base removes the evidence nothing names; only what is
		// still past the bound after it is pressure.
		unnamed, err := s.holdsUnnamedEvidence(ctx, staged, held)
		if err != nil {
			return Snapshot{}, err
		}
		if unnamed {
			compact := func(state *Snapshot) error { state.newBase = true; return nil }
			if held.watch != nil {
				held, err = s.updateState(ctx, held, nil, compact)
			} else {
				err = s.update(ctx, compact)
			}
			if err != nil {
				return Snapshot{}, err
			}
			_, stageErr = s.stageEvidence(ctx, a.Evidence, a.Messages, held)
		}
	}
	if stageErr != nil && !errors.Is(stageErr, errEvidenceBound) {
		return Snapshot{}, stageErr
	}
	// Reconciliation edits source results. A retry must start with the facts
	// that produced the marker, including the original native scope coverage.
	a.Input.Results = slices.Clone(a.Input.Results)
	for i := range a.Input.Results {
		r := &a.Input.Results[i].Result
		r.NativeScopes = maps.Clone(r.NativeScopes)
	}
	stopped := false
	if stageErr != nil {
		if held.watch == nil {
			held.layout = watchLayout{}
		}
		fresh = nil
	}
	// The full-snapshot reader stays available for callers built without
	// the incremental retention policy.
	if _, compactPolicy := any(&held).(watchRetention); held.watch != nil && stageErr != nil && !compactPolicy {
		held.watch = nil
		held.layout = watchLayout{}
		held.publication = publicationIdentity{}
	}
	state, err := s.updateState(ctx, held, fresh, func(state *Snapshot) error {
		// The observer handle rides this update; see Commit.
		if a.NotifierHandle != "" {
			state.NotifierHandle = a.NotifierHandle
		}
		for _, nr := range a.Input.Results {
			if nr.Name == "beads" && nr.Result.Namespace == "" && len(nr.Result.Items) > 0 {
				return errors.New("beads facts require a bound source store")
			}
		}
		if err := stageErr; err != nil {
			if !errors.Is(err, errEvidenceBound) {
				return err
			}
			stopped = true
			state.Input.Results = slices.Clone(state.Input.Results)
			// Named evidence past the bound prunes the oldest unheld history
			// by the bytes still over it, so a later publication removes
			// those files and ingestion resumes. While a retirement is
			// pending, its removal comes first and nothing more is pruned.
			var over evidenceBoundError
			if len(state.RetiredEvidence) == 0 && errors.As(err, &over) {
				cost := func(m Message) int {
					info, err := os.Stat(filepath.Join(s.Dir, "evidence", m.EvidenceHash+".json"))
					if err != nil {
						return 0
					}
					return int(info.Size())
				}
				if policy, ok := any(state).(watchRetention); ok && state.watch != nil {
					if _, err := policy.pruneWatchHistory(ctx, int(over.excess), cost); err != nil {
						return err
					}
				} else {
					state.pruneHistory(int(over.excess), cost)
				}
			}
			// Do not publish references to any partially ingested evidence. Keep prior
			// facts and identities, and publish the failed acquisition coverage itself.
			log.Printf("amq-board: history publication: %q", err.Error())
			found := false
			for i := range state.Input.Results {
				if state.Input.Results[i].Name == "amq-history" {
					r := &state.Input.Results[i].Result
					r.Status = StatusDegraded
					r.ReadFailed = true
					r.ObservedAt = time.Now().UTC()
					r.Detail = historyPublicationDetail(err)
					r.Coverage.Unresolved++
					r.Coverage.Detail = historyPublicationDetail(err)
					found = true
				}
			}
			if !found {
				state.Input.Results = append(state.Input.Results, NamedResult{Name: "amq-history", Result: Result{Status: StatusDegraded, ReadFailed: true, ObservedAt: time.Now().UTC(), Detail: historyPublicationDetail(err), Coverage: Coverage{Unresolved: 1, Detail: historyPublicationDetail(err)}}})
			}
			return nil
		}
		for i := range a.Input.Results {
			nr := &a.Input.Results[i]
			if nr.Name != "claude-tasks" {
				continue
			}
			var admitted []Item
			for _, it := range nr.Result.Items {
				if it.BindingRevision != "" {
					binding, ok := state.ClaudeLists[it.Namespace]
					if !ok || binding.Revision != it.BindingRevision {
						nr.Result.Status = StatusDegraded
						nr.Result.Detail = "a Claude task list binding changed during the read; the next sync reads it again"
						nr.Result.Coverage.Unresolved++
						nr.Result.Coverage.Detail = "Claude list binding changed during acquisition"
						scope := nr.Result.NativeScopes[it.Namespace]
						scope.Complete = false
						nr.Result.NativeScopes[it.Namespace] = scope
						continue
					}
				}
				admitted = append(admitted, it)
			}
			for namespace, scope := range nr.Result.NativeScopes {
				if scope.BindingRevision != "" {
					binding, ok := state.ClaudeLists[namespace]
					if !ok || binding.Revision != scope.BindingRevision {
						scope.Complete = false
						nr.Result.NativeScopes[namespace] = scope
					}
				}
			}
			nr.Result.Items = admitted
		}
		checked := make(map[string]time.Time, len(state.Facts))
		for alias, fact := range state.Facts {
			checked[alias] = state.checkedAt(fact)
		}
		previous := map[string]NamedResult{}
		for _, nr := range state.Input.Results {
			previous[nr.Name] = nr
		}
		stale := map[string]bool{}
		for i, nr := range a.Input.Results {
			if nr.Name == "amq" && (nr.Result.ReadFailed || len(nr.Result.FollowReadErrors) != 0) {
				if old, ok := previous[nr.Name]; ok && old.Result.Status == StatusOK && !old.Result.ReadFailed {
					a.Input.Results[i].Result.Follows = slices.Clone(old.Result.Follows)
					a.Input.Results[i].Result.FollowsRead = false
					if len(a.Input.Results[i].Result.FollowReadErrors) == 0 {
						a.Input.Results[i].Result.FollowReadErrors = []FollowReadError{{Reason: "follow records could not be read"}}
					}
				}
			}
			if old, ok := previous[nr.Name]; ok && nr.Result.ObservedAt.Before(old.Result.ObservedAt) {
				// Disabled and unavailable have no read clock. They are the
				// current source decision, so they supersede an old failure.
				// Panic-recovered and failed reads get their pass clock in
				// readIsolated and keep the ordinary freshness guard.
				if nr.Result.Status != StatusDisabled && nr.Result.Status != StatusUnavailable {
					a.Input.Results[i] = old
					stale[nr.Name] = true
				}
			}
		}
		known := map[string]string{}
		for id, status := range state.Input.Known {
			known[id] = status
		}
		for id, status := range a.Input.Known {
			known[id] = status
		}
		a.Input.Known = known
		var previousRoster, nextRoster []RosterEntry
		for _, old := range state.Input.Results {
			if old.Name == "amq" {
				previousRoster = old.Result.Roster
				break
			}
		}
		for i := range a.Input.Results {
			if a.Input.Results[i].Name == "amq" {
				nextRoster = a.Input.Results[i].Result.Roster
				break
			}
		}
		retainDialogs := lostDialogCandidate(previousRoster, nextRoster)
		var delivered map[deliveredEntry]time.Time
		// The manual sync publishes next's view beside the watch's stored
		// one. mergePublishedUsage picks the published spend side,
		// using the watch's last confirmed time for the held
		// generation as the freshness bound's clock.
		mergedUsage := mergePublishedUsage(held.Usage, a.Usage, held.SourceObservedAt(s.Freshness()), a.Input.Now)
		if retainDialogs {
			var deliveredErr error
			delivered, deliveredErr = s.readDelivered()
			if deliveredErr != nil {
				return deliveredErr
			}
		}
		for i := range a.Input.Results {
			if a.Input.Results[i].Name != "amq" {
				continue
			}
			result := a.Input.Results[i].Result
			roster := slices.Clone(result.Roster)
			observedAt := result.ObservedAt
			var skipped []string
			if result.AMQ != nil {
				skipped = result.AMQ.SkippedSessions
			}
			complete := !result.ReadFailed && result.Status == StatusOK
			state.ProcessGoneSince = retainProcessGoneObservation(state.ProcessGoneSince, roster, complete, skipped, observedAt)
			if retainDialogs {
				retainDialogIncidents(previousRoster, mergedUsage, roster, delivered, observedAt)
			}
			keepDialogClearTimes(previousRoster, mergedUsage, roster, observedAt, complete)
			a.Input.Results[i].Result.Roster = roster
		}
		state.Input = a.Input
		state.Usage = mergedUsage
		// Observations belong to the same read as the selected usage view. A
		// held read keeps its confirmations; a deliberate clear drops both.
		if state.Usage == a.Usage {
			state.ModelObservations = a.ModelObservations
		}
		// Uses are history: a pass that read none keeps the held ones.
		state.ModelUses = state.ModelUses.Merge(a.ModelUses, state.PrunedBefore)
		state.UsageState = a.UsageState
		// Evidence staged before a concurrent prune can belong to a message
		// that is now pruned; it is retired like the prune's own evidence.
		var skipped []string
		defer func() {
			if state.watch == nil {
				state.retireEvidence(skipped)
				return
			}
			if len(skipped) == 0 {
				return
			}
			remaining := make(map[string]bool, len(skipped))
			for _, hash := range skipped {
				if hash != "" {
					remaining[hash] = true
				}
			}
			state.HistoryRange(func(m Message) bool { delete(remaining, m.EvidenceHash); return len(remaining) > 0 })
			if state.RetiredEvidence == nil {
				state.RetiredEvidence = make(map[string]uint64)
			}
			for hash := range remaining {
				state.RetiredEvidence[hash] = 0
			}
		}()
		for _, m := range a.Messages {
			if state.Pruned(m.ID) {
				skipped = append(skipped, m.EvidenceHash)
				continue
			}
			previous, published := state.HistoryMeta(m.Key)
			if !published {
				if _, err := os.Lstat(filepath.Join(s.Dir, "evidence", m.EvidenceHash+".json")); os.IsNotExist(err) {
					return errEvidenceSwept
				}
			} else {
				// Every changed row is authenticated in updateState. With a
				// pinned hash and new locations, that same check proves the
				// old immutable content, without loading its envelope twice.
				checkOld := state.watch == nil || previous.EvidenceHash != m.EvidenceHash || equalCopies(previous.Copies, m.Copies)
				if checkOld && state.watch != nil {
					var err error
					previous, err = state.HistoryLoad(ctx, m.Key)
					if err != nil {
						return err
					}
				}
				if checkOld {
					same, err := s.sameAcquisition(ctx, previous, m)
					if err != nil {
						return err
					}
					if !same {
						return fmt.Errorf("published message changed content: %s", m.Key)
					}
					if state.changedMessages != nil && samePublishedRow(previous, m) {
						continue
					}
				}
				seen := map[string]bool{}
				for _, copy := range m.Copies {
					seen[copy.Root+"#"+copy.Session] = true
				}
				for _, copy := range previous.Copies {
					if !seen[copy.Root+"#"+copy.Session] {
						m.Copies = append(m.Copies, copy)
					}
				}
			}
			if state.changedMessages != nil {
				state.changedMessages[m.Key] = true
			}
			state.Messages[m.Key] = m
		}
		// A degraded history read cannot prove receipts are gone. Preserve
		// the last good evidence until one complete read replaces it.
		historyFailed := false
		for _, nr := range a.Input.Results {
			if nr.Name == "amq-history" && (nr.Result.ReadFailed || nr.Result.Status != StatusOK) {
				historyFailed = true
			}
		}
		if historyFailed {
			if state.AnswerReceipts == nil {
				state.AnswerReceipts = a.AnswerReceipts
			}
		} else {
			state.AnswerReceipts = a.AnswerReceipts
		}
		state.FactsDigest = digest
		if state.watch == nil {
			state.observeMessages(time.Now().UTC())
		} else {
			state.observeWatchUpdates(time.Now().UTC())
		}
		var beadsResults int
		beadsPassComplete := true
		configuredBeadsNamespaces := map[string]bool{}
		for sourceIndex, nr := range a.Input.Results {
			if nr.Name != "beads" && nr.Name != "codex-goals" && nr.Name != "claude-tasks" || stale[nr.Name] {
				if nr.Name == "beads" {
					beadsResults++
					beadsPassComplete = false
				}
				continue
			}
			scopes := nr.Result.NativeScopes
			if nr.Name == "beads" {
				beadsResults++
				scopes = map[string]NativeScope{nr.Result.Namespace: {Complete: beadsComplete(nr.Result)}}
			}
			present := map[string]bool{}
			for _, it := range nr.Result.Items {
				it.Source = nr.Name
				if nr.Name == "beads" {
					it.Namespace = nr.Result.Namespace
				}
				alias, ok := nativeAlias(nr.Name, it)
				_, scoped := scopes[it.Namespace]
				if !ok || !scoped {
					a.Input.Results[sourceIndex].Result.Status = StatusDegraded
					a.Input.Results[sourceIndex].Result.Detail = "a task record had no valid identity or scope and was skipped"
					a.Input.Results[sourceIndex].Result.Coverage.Skipped++
					a.Input.Results[sourceIndex].Result.Coverage.Detail = "native fact identity or scope rejected"
					scope := scopes[it.Namespace]
					scope.Complete = false
					scopes[it.Namespace] = scope
					continue
				}
				present[alias] = true
				id := state.Aliases[alias]
				if id == "" {
					var err error
					id, err = randomID("task-")
					if err != nil {
						return err
					}
					state.Anchors[alias] = id
					state.Aliases[alias] = id
					state.ownTaskFacts()
					state.Tasks[id] = Task{ID: id, Title: it.Title, Authority: alias, Aliases: []string{alias}, AdmissionAnchors: []string{alias}}
				}
				canonical, err := state.ResolveTaskID(id)
				if err != nil {
					return err
				}
				state.Aliases[alias] = canonical
				// An unchanged fact keeps its time; a fact in a complete
				// scope reads as checked with its source (checkedAt).
				old, seen := state.Facts[alias]
				if seen && !old.Missing && sameItem(old.Fact, it) {
					continue
				}
				if !nr.Result.ObservedAt.Before(old.ObservedAt) {
					state.ownTaskFacts()
					state.Facts[alias] = AliasFact{Alias: alias, Fact: it, ObservedAt: nr.Result.ObservedAt}
				}
			}
			// A complete scope marks what it no longer reports missing. An
			// incomplete scope stamps what it reported, since checkedAt
			// cannot tell its reported facts from the rest.
			for namespace, scope := range scopes {
				for alias, fact := range state.Facts {
					if fact.Fact.Source != nr.Name || fact.Fact.Namespace != namespace {
						continue
					}
					switch {
					case scope.Complete && !present[alias] && !fact.Missing:
						fact.Missing = true
					case !scope.Complete && present[alias] && fact.ObservedAt.Before(nr.Result.ObservedAt):
						fact.ObservedAt = nr.Result.ObservedAt
					default:
						continue
					}
					state.ownTaskFacts()
					state.Facts[alias] = fact
				}
			}
			if nr.Name == "beads" {
				if nr.Result.Namespace == "" || !beadsComplete(nr.Result) || !scopes[nr.Result.Namespace].Complete {
					beadsPassComplete = false
				} else {
					configuredBeadsNamespaces[nr.Result.Namespace] = true
				}
			}
		}
		// When every configured beads tracker source in this pass completed,
		// mark beads facts from any unconfigured namespace Missing so they
		// become historical while preserving permanent task IDs.
		if beadsResults > 0 && beadsPassComplete && len(configuredBeadsNamespaces) > 0 {
			for alias, fact := range state.Facts {
				if fact.Fact.Source != "beads" || configuredBeadsNamespaces[fact.Fact.Namespace] || fact.Missing {
					continue
				}
				fact.Missing = true
				state.ownTaskFacts()
				state.Facts[alias] = fact
			}
		}
		results := append([]NamedResult(nil), state.Input.Results...)
		for i := range results {
			results[i].Result.Items = storedItems(results[i].Result.Items)
		}
		state.Input.Results = results
		// A fact's checked time never moves back: when the new results no
		// longer show a later check, that check is stored on the fact.
		for alias, fact := range state.Facts {
			if at := checked[alias]; at.After(state.checkedAt(fact)) {
				fact.ObservedAt = at
				state.ownTaskFacts()
				state.Facts[alias] = fact
			}
		}
		return nil
	})
	if err == nil && stopped {
		return state, errEvidenceBound
	}
	return state, err
}

// hasUnconfiguredBeadsNamespaces reports whether held still carries current
// beads facts outside the complete beads namespaces configured for this pass.
func (s Snapshot) hasUnconfiguredBeadsNamespaces(results []NamedResult) bool {
	var beadsResults int
	configured := map[string]bool{}
	for _, nr := range results {
		if nr.Name != "beads" {
			continue
		}
		beadsResults++
		if nr.Result.Namespace == "" || !beadsComplete(nr.Result) {
			return false
		}
		configured[nr.Result.Namespace] = true
	}
	if beadsResults == 0 || len(configured) == 0 {
		return false
	}
	for _, fact := range s.Facts {
		if fact.Fact.Source == "beads" && !fact.Missing && !configured[fact.Fact.Namespace] {
			return true
		}
	}
	return false
}

// A carried watch row has no body in memory. Its verified hash proves body
// equality only against the same record. Other encodings and supplied bodies
// still require the original bytes for the acquisition comparison.
func (s Store) sameAcquisition(ctx context.Context, before, after Message) (bool, error) {
	if after.bodyReleased && after.Body == "" && before.EvidenceHash == after.EvidenceHash {
		before.Body = ""
	} else {
		for _, m := range []*Message{&before, &after} {
			if !m.bodyReleased || m.Body != "" {
				continue
			}
			full, err := s.verifyResolvedMessage(ctx, map[string]Message{m.Key: *m}, m.Key, m.Key, nil)
			if err != nil {
				return false, err
			}
			m.Body = full.Body
		}
	}
	before.bodyReleased, after.bodyReleased = false, false
	return sameAcquiredMessage(before, after), nil
}

// After the immutable acquisition fields compare equal, only the fields the
// publisher owns and the observed locations can require a journal update.
func samePublishedRow(before, after Message) bool {
	if before.EvidenceHash != after.EvidenceHash || before.Root != after.Root || before.Session != after.Session ||
		(after.Derived != nil && before.Derived != after.Derived) || (before.Copies == nil) != (after.Copies == nil) {
		return false
	}
	return slices.EqualFunc(before.Copies, after.Copies, func(x, y MessageCopy) bool {
		return x.Root == y.Root && x.Session == y.Session && (x.Agents == nil) == (y.Agents == nil) && slices.Equal(x.Agents, y.Agents)
	})
}

// sameAcquiredMessage compares immutable facts. Routing copies, publisher
// derivations and alternate evidence encodings can differ for the same record.
func sameAcquiredMessage(before, after Message) bool {
	before.Root, after.Root = "", ""
	before.Session, after.Session = "", ""
	before.Copies, after.Copies = nil, nil
	before.Derived, after.Derived = nil, nil
	if before.Body == after.Body {
		before.Body, after.Body = "", ""
	}
	if before.EvidenceHash == after.EvidenceHash && reflect.DeepEqual(before, after) {
		return true
	}
	// Preserve wire equality for equivalent metadata (such as omitted empty
	// labels) and for records observed with distinct evidence hashes.
	before.EvidenceHash, after.EvidenceHash = "", ""
	a, _ := json.Marshal(before)
	b, _ := json.Marshal(after)
	return bytes.Equal(a, b)
}

// storedItems is the part of a result's items that a published state keeps:
// Project reads only forge items back, and source facts hold the native
// ones. They are ordered by ref, so a refresh that reorders a source's items
// publishes no change.
func storedItems(items []Item) []Item {
	var forge []Item
	for _, it := range items {
		if it.Ref.Kind == RefForge {
			forge = append(forge, it)
		}
	}
	sort.SliceStable(forge, func(i, j int) bool { return forge[i].Ref.String() < forge[j].Ref.String() })
	return forge
}

// OwnerAction applies one exact local operator correction. Source reports
// cannot clear cancellations or override these bindings.
type OwnerAction struct {
	Kind, TaskID, MessageKey, Scope string
	// MessageKeys names the messages of one dismiss or undismiss that takes
	// several. All of them change, or none.
	MessageKeys []string
	// AnyKind lets a dismissal hide a request too. Only the owner's terminal
	// command sets it, in code: no page request, file or snapshot carries it.
	AnyKind bool `json:"-"`
}

func (s Store) Apply(ctx context.Context, a OwnerAction) (string, error) {
	id := a.TaskID
	err := s.update(ctx, func(state *Snapshot) error {
		if id != "" {
			var err error
			id, err = state.ResolveTaskID(id)
			if err != nil {
				return err
			}
		}
		resolveMessage := func() error {
			key, ok := state.ResolvePublicMessageKey(a.MessageKey)
			if !ok {
				return state.PublicMessageKeyError(a.MessageKey)
			}
			a.MessageKey = key
			return nil
		}
		switch a.Kind {
		case "attach", "detach":
			task, ok := state.Tasks[id]
			if !ok {
				return errors.New("task not found")
			}
			if err := resolveMessage(); err != nil {
				return err
			}
			remove := func(task Task) Task {
				var kept []string
				for _, key := range task.Attachments {
					if key != a.MessageKey {
						kept = append(kept, key)
					}
				}
				task.Attachments = kept
				var keptBindings []ModelAttachment
				for _, b := range task.ModelAttachments {
					if b.Unit.MessageKey != a.MessageKey {
						keptBindings = append(keptBindings, b)
					}
				}
				task.ModelAttachments = keptBindings
				return task
			}
			transferWholeMessage := a.Kind == "attach"
			if a.Kind == "detach" {
				task = remove(task)
			} else if transferWholeMessage {
				found := false
				for _, key := range task.Attachments {
					if key == a.MessageKey {
						found = true
					}
				}
				if !found {
					task.Attachments = append(task.Attachments, a.MessageKey)
				}
			}
			state.Tasks[id] = task
			if a.Kind != "detach" {
				state.Dismissed[a.MessageKey] = false
			}

		case "dismiss", "undismiss":
			return s.setDismissed(ctx, state, a)
		case "cancel", "reopen":
			cancelled := a.Kind == "cancel"
			if a.Scope != "action" {
				return errors.New("cancel/reopen are for exact request actions; --scope action and --message required")
			}
			if err := resolveMessage(); err != nil {
				return err
			}
			state.ActionCancelled[a.MessageKey] = cancelled
		default:
			return errors.New("unknown owner action")
		}
		return nil
	})
	return id, err
}

type projectionMode int

const (
	fullProjection projectionMode = iota
	summaryProjection
	checkProjection
	taskProjection
	planProjection
)

// ProjectSummary omits request classification digests from displays that
// never expose them. Full model JSON and classifiers use ProjectFresh.
func (s Snapshot) ProjectSummary(cfg Config, now time.Time, version string, fresh Freshness) Model {
	return projectSnapshot(s, cfg, now, version, fresh, nil, nil, summaryProjection)
}

// Project is pure: one admitted task produces one card, regardless of source
// link graphs. Requests are projected separately and stay outside task and
// WIP counts. Forge items that no task claims as the same work become Flow
// cards, never tasks.
func (s Snapshot) Project(cfg Config, now time.Time, version string) Model {
	return projectSnapshot(s, cfg, now, version, Freshness{}, nil, nil, fullProjection)
}

// ProjectFresh lets current successful reads age from this watch's last
// completed pass. Its stamp must name this exact generation. Failed reads
// remain at their last successful observation.
func (s Snapshot) ProjectFresh(cfg Config, now time.Time, version string, fresh Freshness) Model {
	return projectSnapshot(s, cfg, now, version, fresh, nil, nil, fullProjection)
}

// ProjectFreshCached reuses one reader's request index for a generation;
// the snapshot remains a value and never owns that process memory.
func (s Snapshot) ProjectFreshCached(cfg Config, now time.Time, version string, fresh Freshness, memo *RequestMemo) Model {
	return projectSnapshot(s, cfg, now, version, fresh, memo, nil, fullProjection)
}

// ProjectCheck projects private exact facts for Check, retention, and notice
// joins. Check problems keep private request IDs until their public rendering.
// Flow still places the cards that seat and one-way door checks use.
func (s Snapshot) ProjectCheck(cfg Config, now time.Time, fresh Freshness) Model {
	return projectSnapshot(s, cfg, now, "notice", fresh, nil, nil, checkProjection)
}

// ProjectCheckWith runs ProjectCheck using a caller-owned ObligationState to
// reuse per-thread reductions across watch passes.
func (s Snapshot) ProjectCheckWith(cfg Config, now time.Time, fresh Freshness, obs *ObligationState) Model {
	return s.ProjectCheckCached(cfg, now, fresh, obs, nil)
}

// ProjectCheckCached reuses the immutable request graph for a quiet floor
// pass. The projection still evaluates every deadline against now.
func (s Snapshot) ProjectCheckCached(cfg Config, now time.Time, fresh Freshness, obs *ObligationState, memo *RequestMemo) Model {
	return projectSnapshot(s, cfg, now, "notice", fresh, memo, obs, checkProjection)
}

func projectSnapshot(s Snapshot, cfg Config, now time.Time, version string, fresh Freshness, memo *RequestMemo, obs *ObligationState, mode projectionMode) Model {
	// Root identity is local to this projection. Parallel projections do not
	// share it, and the next read observes a replaced project root.
	return projectSnapshotWithIdentities(s, cfg, now, version, fresh, memo, obs, mode, newProjectIdentityCache())
}

func projectSnapshotWithIdentities(s Snapshot, cfg Config, now time.Time, version string, fresh Freshness, memo *RequestMemo, obs *ObligationState, mode projectionMode, identities projectIdentityCache) Model {
	checkOnly := mode == checkProjection
	display := mode == summaryProjection || mode == fullProjection
	s = s.publicPictureView()
	s = s.projectionSnapshot()
	input := s.Input
	measurements := make(map[string]time.Time, len(input.Results))
	for _, result := range input.Results {
		measurements[result.Name] = result.Result.ObservedAt
	}
	input.Results = append([]NamedResult(nil), s.Input.Results...)
	for i := range input.Results {
		input.Results[i] = publicClaudeResult(s, input.Results[i])
	}
	beadDatabase, beadDatabaseOK := projectBeadDatabase(input.Results)
	input.Config = cfg
	input.Now = now
	input.Version = version
	// ProjectFresh does not reinterpret measured facts as new facts. Its
	// matching stamp only confirms whether the persisted check ran here.
	hasStamp := fresh.appliesTo(s.Generation, s.PublishedAt)
	var forge []Item
	for i := range input.Results {
		nr := input.Results[i]
		for _, it := range nr.Result.Items {
			if it.Ref.Kind == RefForge {
				it.Source = nr.Name
				forge = append(forge, it)
			}
		}
		input.Results[i].Result.Items = nil
	}
	m := Build(input)
	m.labelKey = s.labelKey
	m.BaseRoot = s.BaseRoot
	m.baseRootInput = s.baseRootInput
	for i := range m.Sources {
		m.Sources[i].baseRoot = s.BaseRoot
		m.Sources[i].labelKey = s.labelKey
	}
	// A stored usage view is immutable; a read shares it and attachUsage
	// marks a copy.
	m.Usage = s.Usage
	m.usageMeasuredAt = s.Usage.ReadAt()
	m.UsageState = s.UsageState
	attachUsage(&m)
	m.Generation = s.Generation
	m.PublishedAt = s.PublishedAt
	m.Config = cfg
	m.freshness = fresh
	if hasStamp {
		m.ConfirmedAt = fresh.At
	}
	m.GeneratedAt = now

	MarkStale(&m)
	for i := range m.Columns {
		m.Columns[i].Cards = []Card{}
	}
	m.Historical = []Card{}
	if display {
		m.Catalogue = s.Catalogue()
		m.Redirects = s.redirects()
	}
	attached := map[string]bool{}
	ids := make([]string, 0, len(s.Tasks))
	for id := range s.Tasks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		task := s.Tasks[id]
		if task.RedirectTo != "" {
			continue
		}
		for _, key := range task.Attachments {
			attached[key] = true
		}

		it := task.Fact
		it.Title = task.Title
		if task.Authority == "operator" {
			it.Ref = Ref{Kind: "task", ID: id}
		}
		it.Mentions = nil
		col, _ := Place([]Item{it})
		if task.SourceMissing {
			col = ColumnHistorical
		}
		if col == ColumnHidden {
			col = ColumnHistorical
		}
		if task.Authority == "operator" && col != ColumnHistorical {
			col = ColumnUnclaimed
		}
		if task.Cancelled {
			col = ColumnHistorical
		}
		card := Card{Inferred: task.Inferred, Cancelled: task.Cancelled, ID: id, Title: task.Title, Column: col, Reason: it.Reason, ReasonSource: it.Source, Items: []Item{it}, Owners: []Owner{}, WaitsOn: it.WaitsOn, Marks: []string{}, Actions: []Action{}, Refs: []Ref{}, UpdatedAt: it.UpdatedAt, Aliases: task.Aliases}
		card.SourceObservedAt = task.ObservedAt
		card.Summary = cardSummary(card.Items)
		card.Authority = task.Authority
		card.current = !task.Cancelled && !task.SourceMissing
		// A one-way door rides the card on every face, not only Flow: the
		// text face writes "[One-way door]" beside the title.
		if cardDoor(card) == DoorOneWay {
			card.Marks = append(card.Marks, "One-way door")
		}
		for _, alias := range task.Aliases {
			fact := s.Facts[alias]
			card.SourceFacts = append(card.SourceFacts, fact)
			if alias != task.Authority {
				secondary := fact.Fact
				secondary.Evidence = append(append([]Evidence{}, secondary.Evidence...), Evidence{Field: "source_title", Value: secondary.Title}, Evidence{Field: "authority", Value: "secondary alias", Text: alias})
				card.Items = append(card.Items, secondary)
				if fact.Fact.State != it.State {
					card.Marks = append(card.Marks, "source disagreement: "+alias+" reports "+string(fact.Fact.State))
				}
			}
		}
		if task.Inferred {
			card.Marks = append(card.Marks, "owner-adopted inferred/requested outcome")
		}
		card.ModelAttachments = task.ModelAttachments
		if col == ColumnHistorical {
			card.Historical = true
			card.HistoryStatus = "recorded " + string(it.State)
		}
		if it.State == StateDone {
			card.HistoryStatus = "completed"
		}
		if task.Cancelled {
			card.HistoryStatus = "owner-cancelled"
			card.Marks = append(card.Marks, "owner-cancelled; retained outside current work")
		}
		if task.SourceMissing {
			card.Historical = true
			if !task.Cancelled {
				card.HistoryStatus = "not reported"
			}
			card.Reason.Text = "Historical; source no longer reports this task. Last recorded: " + card.Reason.Text
			card.Marks = append(card.Marks, "source no longer reports this task; last recorded state retained")
		}
		if it.Owner.Kind != OwnerNone {
			card.Owners = append(card.Owners, it.Owner)
		}
		if it.HostAttribution != nil {
			card.Marks = append(card.Marks, "container attribution: "+ownerLabel(*it.HostAttribution, nil))
		}
		if it.NativeOwner != "" {
			card.Marks = append(card.Marks, "native owner: "+it.NativeOwner)
		}
		if it.Container != "" {
			card.Related = append(card.Related, Token{Ref: Ref{Kind: "container", ID: it.Container}, Basis: "native context"})
		}
		if it.State == StateActive {
			card.Marks = append(card.Marks, "tracker progress; execution not observed")
		}
		for _, alias := range task.Aliases {
			if strings.HasPrefix(alias, "beads:") {
				fact := s.Facts[alias].Fact
				card.Refs = append(card.Refs, fact.Ref)
				if mode == taskProjection || mode == planProjection {
					continue // Task and plan projections only need the bead ID.
				}
				if !beadDatabaseOK || !validBeadDatabase(fact, beadDatabase) {
					if !slices.Contains(card.Marks, beadDatabaseActionRefused) {
						card.Marks = append(card.Marks, beadDatabaseActionRefused)
					}
					continue
				}
				if action, ok := ShowBeadProject(s.BaseRoot, "", fact, beadDatabase, input.Known); ok {
					card.Actions = append(card.Actions, action)
				}
				if alias == task.Authority && col == ColumnUnclaimed && fact.State == StateOpenUnowned && (fact.Owner.Kind == OwnerNone || fact.Owner.Kind == "") {
					if action, ok := ClaimBeadProject(s.BaseRoot, "", fact, beadDatabase, input.Known); ok {
						card.Actions = append(card.Actions, action)
					}
				}
			}
		}
		for _, key := range task.Attachments {
			message, ok := s.Messages[key]
			if !ok {
				if hr := snapshotHistoryReader(s); hr != nil {
					if _, exists := hr.HistoryMeta(key); exists {
						ctx := context.Background()
						if s.evidence != nil && s.evidence.ctx != nil {
							ctx = s.evidence.ctx
						}
						loaded, err := loadHistoryEnvelope(ctx, hr, key)
						if err != nil {
							if s.evidence != nil && s.evidence.err == nil {
								s.evidence.err = err
							}
							continue
						}
						message, ok = loaded, true
					}
				}
			}
			if !ok {
				continue
			}
			message.Derived = nil
			card.Attachments = append(card.Attachments, Attachment{Message: message, Cancelled: s.ActionCancelled[key]})
			if mode == taskProjection || mode == planProjection {
				continue
			}
			card.Actions = append(card.Actions, messageActionsCached(message, identities)...)
			card.Actions = append(card.Actions, newOwnerAction("Detach this evidence from this task", "amq-board", "detach", "--task", id, "--message", key))
			operation := "cancel"
			if s.ActionCancelled[key] {
				operation = "reopen"
			}
			card.Actions = append(card.Actions, newOwnerAction(operation+" this request action", "amq-board", operation, "--scope", "action", "--message", key))
		}
		if card.Historical {
			m.Historical = append(m.Historical, card)
			continue
		}
		for i := range m.Columns {
			if m.Columns[i].ID == col {
				m.Columns[i].Cards = append(m.Columns[i].Cards, card)
			}
		}
	}
	var open map[string]bool
	var asks []Ask
	var openWork []openWorkAsk
	var mergedReviews []mergedReviewAsk
	var obligations map[string][]*thread.Obligation
	var answeredDoors map[string]bool
	var withdrawnPRs map[string]bool
	if checkOnly && obs != nil {
		open, asks, openWork, mergedReviews, answeredDoors, withdrawnPRs = obs.projectAsksAndDoorsAt(s, cfg, now, cfg.obligationCutoff(now))
	} else {
		open, asks, openWork, mergedReviews, obligations, answeredDoors, withdrawnPRs = s.projectAsksAndDoorsAt(cfg, now, cfg.obligationCutoff(now))
	}
	m.Asks = asks
	m.obligations = obligations
	m.openWork = openWork
	m.mergedReviews = mergedReviews
	m.SeenTasks = seenTaskRefs(asks)
	m.AnsweredDoors = answeredDoors
	m.withdrawnPRs = withdrawnPRs
	// One direct-reference reduction serves every recipient. The latest
	// nonclosing status controls the hold; its labels leave the request open.
	// ObligationState already computes openWork[i].blocked per component.
	if !checkOnly || obs == nil || memo != nil {
		index := newNoticeRequestIndex(s)
		if memo != nil {
			memo.mu.Lock()
			memo.reset(s.Generation)
			if memo.envelopes == nil {
				memo.envelopes = map[string]Message{}
			}
			memo.mu.Unlock()
			index = s.requestIndexFor(memo)
			index.memo = memo
			index.cacheEnvelopes = true
		}
		index.identities = identities
		for i := range openWork {
			msg, ok := index.envelopes[openWork[i].Key]
			if !ok {
				msg = index.envelope(openWork[i].Key)
			}
			recipient := RequestRecipient{Session: openWork[i].Owner.Session, Handle: openWork[i].Owner.Handle, Scoped: true}
			recipient.DirectReplies = index.directReplies(msg, recipient.participant())
			progress := index.resolveRecipientProgress(msg, recipient)
			if progress != nil && obs == nil {
				for _, key := range index.lastRef[msg.Namespace+"#"+msg.ID] {
					rm := index.envelope(key)
					if rm.ID == progress.MessageID && (slices.Contains(rm.Labels, "blocked") || slices.ContainsFunc(rm.Labels, func(label string) bool { return strings.HasPrefix(label, "blocked-") })) {
						openWork[i].blocked = true
						break
					}
				}
			}
		}
	}
	if len(m.Instructions) > 0 {
		progressIndex := newNoticeRequestIndex(s)
		progressIndex.identities = identities
		for i := range m.Instructions {
			if m.Instructions[i].State != "open" {
				continue
			}
			progressAt := instructionProgressAt(progressIndex, m.Instructions[i])
			if !progressAt.IsZero() {
				m.Instructions[i].ProgressAt = progressAt.UTC().Format(time.RFC3339Nano)
			}
			m.Instructions[i].Overdue = ownerInstructionIsOverdue(m.Instructions[i], now)
		}
	}
	if mode == taskProjection || mode == planProjection {
		// Flow checks whether another card already represents an open
		// obligation. Only its opener can supply that message link.
		var openers []Message
		for _, work := range openWork {
			key := work.Key
			if !attached[key] && s.requestCandidate(key, s.Messages[key].Kind) {
				openers = append(openers, s.messageEnvelope(key))
				attached[key] = true
			}
		}
		s.relateAsks(m.Columns, openers, input.Known, identities)
	} else if display {
		m.Orders = s.standingOrders()
		m.Requests = s.requestViewWithMemoConfig(cfg, now, open, memo, mode == fullProjection, obligations, identities)

		var unattached []Message
		for _, list := range [][]Request{m.Requests.Recent, m.Requests.Older, m.Requests.Undated} {
			for _, r := range list {
				if !attached[r.Message.Key] {
					unattached = append(unattached, r.Message)
				}
			}
		}
		s.relateAsks(m.Columns, unattached, input.Known, identities)
	}
	for i := range m.Columns {
		sortCards(m.Columns[i].ID, m.Columns[i].Cards)
	}
	var amqCtx *AMQContext
	for _, nr := range input.Results {
		if nr.Name == "amq" && nr.Result.AMQ != nil {
			amqCtx = nr.Result.AMQ
		}
	}
	sessionPaths, peers := amqRoutes(amqCtx)
	gone := map[string]bool{}
	if amqCtx != nil {
		for _, p := range amqCtx.PeerRootsGone {
			gone[p] = true
		}
	}
	m.UnreachableRequesters = unreachableRequesters(asks, peers, gone)
	buildFlow(&m, forge, input, measurements)
	if display {
		m.Next = selectNext(m.Columns)
	}
	if mode == taskProjection {
		// The task report consumes staged cards and source health only.
		publicReferences(&m, checkOnly)
		return m
	}
	if mode == planProjection {
		// The stored plan also consumes verified review outcomes and live
		// stations, without adding the board's other display projections.
		m.Requests = s.requestViewWithMemoConfig(cfg, now, open, memo, false, obligations, identities)
		attachCardReviewVerdicts(&m)
		buildFloor(&m, measurements["amq"], cfg, now, s.NotifierHandle)
		publicReferences(&m, checkOnly)
		return m
	}
	attachCardReviewVerdicts(&m)
	addRadarFlowCards(&m, now)
	for i := range m.Asks {
		if m.Asks[i].Human && m.Asks[i].Kind == "question" && !m.Asks[i].Ruling {
			permissionLearning := m.Asks[i].question != nil && permlearn.IsQuestion(m.Asks[i].question.Labels)
			if m.Asks[i].ReplyBy.IsZero() && cfg.OwnerQuestionReminder > 0 && !permissionLearning {
				m.Asks[i].reminderBy = pausedDeadline(m.Asks[i].Opened, m.Asks[i].Opened.Add(cfg.OwnerQuestionReminder), s.AwayPeriods)
			}
			m.Asks[i].ReplyBy = pausedDeadline(m.Asks[i].Opened, m.Asks[i].ReplyBy, s.AwayPeriods)
		}
	}
	buildFloor(&m, measurements["amq"], cfg, now, s.NotifierHandle)
	if slices.ContainsFunc(m.Stations, func(st Station) bool { return st.Counted && !st.Wake.Live && !st.Wake.Parked }) {
		m.externalMailboxes = launch.ReadExternalMailboxes(m.BaseRoot)
	}
	s.attachOpenReviews(&m)
	s.attachAMQPRReviews(&m)
	s.attachStoppedSeatUpdates(&m, memo)
	if !checkOnly {
		buildInbox(&m, s, s.AnswerReceipts, sessionPaths, peers, cfg, now, decidedWindow(cfg), identities)
		s.attachModelHistoryReport(&m, now)
	}
	publicReferences(&m, checkOnly)
	return m
}

// publicReferences replaces the private references of a finished projection.
// A check shows no message, so it keeps those references.
func publicReferences(m *Model, checkOnly bool) {
	publicContainerReferences(m)
	if !checkOnly {
		publicMessageReferences(m)
	}
}

// publicContainerReferences applies one opaque reference after native joins
// have used their private source IDs. It never rewrites the stored source
// items or their alias slices, which later acquisitions still need.
func publicContainerReferences(m *Model) {
	rewriteCards := func(cards []Card) {
		for i := range cards {
			card := &cards[i]
			card.Authority = publicContainerAlias(card.Authority, m.labelKey)
			card.Aliases = publicContainerAliases(card.Aliases, m.labelKey)
			references := map[string]Ref{}
			for j := range card.Items {
				if item := card.Items[j]; item.Container != "" {
					ref := Ref{Kind: "container", ID: item.Container}
					if !isOpaqueContainerID(item.Container) {
						ref = publicContainerRef(m.labelKey, item.Source, item.Container)
					}
					references[item.Container] = ref
				}
				card.Items[j] = publicContainerItem(card.Items[j], m.labelKey)
			}
			card.SourceFacts = publicContainerFacts(card.SourceFacts, m.labelKey)
			for j := range card.Related {
				if card.Related[j].Ref.Kind == "container" && card.Related[j].Ref.ID != "" {
					ref, ok := references[card.Related[j].Ref.ID]
					if !ok {
						if isOpaqueContainerID(card.Related[j].Ref.ID) {
							continue
						}
						ref = publicContainerRef(m.labelKey, "", card.Related[j].Ref.ID)
					}
					card.Related[j].Ref = ref
				}
			}
		}
	}
	for i := range m.Columns {
		rewriteCards(m.Columns[i].Cards)
	}
	rewriteCards(m.Historical)
	rewriteCards(m.Forge)
	// Snapshot.Catalogue owns its public entries, including the direct CLI face.
}

func publicContainerItem(item Item, labelKey []byte) Item {
	if item.Container != "" && !isOpaqueContainerID(item.Container) {
		item.Container = publicContainerRef(labelKey, item.Source, item.Container).ID
	}
	item.Namespace, _ = publicNativeNamespace(labelKey, item.Source, item.Namespace)
	copiedRelations := false
	for i := range item.Relations {
		if item.Relations[i].To.Kind != "container" || item.Relations[i].To.ID == "" || isOpaqueContainerID(item.Relations[i].To.ID) {
			continue
		}
		if !copiedRelations {
			item.Relations = slices.Clone(item.Relations)
			copiedRelations = true
		}
		item.Relations[i].To = publicContainerRef(labelKey, item.Source, item.Relations[i].To.ID)
	}
	return item
}

func publicContainerFacts(facts []AliasFact, labelKey []byte) []AliasFact {
	if facts == nil {
		return nil
	}
	out := make([]AliasFact, len(facts))
	for i, fact := range facts {
		out[i] = fact
		out[i].Alias = publicContainerAlias(fact.Alias, labelKey)
		out[i].Fact = publicContainerItem(fact.Fact, labelKey)
	}
	return out
}

// Task aliases share their backing arrays with public cards and catalogue
// entries. Clone before rewriting, or redaction would destroy private joins.
func publicContainerAliases(aliases []string, labelKey []byte) []string {
	if aliases == nil {
		return nil
	}
	out := make([]string, len(aliases))
	for i, alias := range aliases {
		out[i] = publicContainerAlias(alias, labelKey)
	}
	return out
}

// relateAsks adds one related token to each current card per request that
// no task holds and whose subject, body, or refs name the card's bead id,
// newest request first.
// The longest candidate in the bead vocabulary wins, so a mention of a
// longer known id never names its prefix. A related ask is context only:
// placement, counts, attachments, actions, and lifecycle stay as projected.
func (s Snapshot) relateAsks(columns []ColumnView, asks []Message, known map[string]string, identities projectIdentityCache) {
	type position struct{ column, card int }
	byBead := map[string][]position{}
	for i := range columns {
		for j, card := range columns[i].Cards {
			for _, ref := range card.Refs {
				if ref.Kind == RefBead {
					byBead[ref.ID] = append(byBead[ref.ID], position{i, j})
				}
			}
		}
	}
	if len(byBead) == 0 {
		return
	}
	newest := append([]Message(nil), asks...)
	sort.SliceStable(newest, func(i, j int) bool { return askNewer(newest[i], newest[j]) })
	for _, ask := range newest {
		ref, ok := AMQMessage(ask.Key)
		if !ok {
			continue
		}
		linked := map[position]bool{}
		for _, token := range s.messageDerived(ask.Key).BeadTokens {
			for _, id := range BeadCandidates(token) {
				positions, current := byBead[id]
				if _, ok := known[id]; !ok && !current {
					continue
				}
				for _, p := range positions {
					if linked[p] {
						continue
					}
					linked[p] = true
					t := Token{Ref: ref, Relation: string(RelationRelated), Basis: strings.ReplaceAll(ask.Kind, "_", " ") + ": " + cleanTitle(ask.Subject), Inferred: true}
					if actions := messageActionsCached(ask, identities); len(actions) > 0 {
						t.Action = &actions[0]
					}
					card := &columns[p.column].Cards[p.card]
					card.Related = append(card.Related, t)
				}
				break
			}
		}
	}
}

// askNewer orders asks newest first by creation time, then by key.
func askNewer(a, b Message) bool {
	at, aerr := time.Parse(time.RFC3339Nano, a.Created)
	bt, berr := time.Parse(time.RFC3339Nano, b.Created)
	if aerr == nil && berr == nil {
		if !at.Equal(bt) {
			return at.After(bt)
		}
	} else if a.Created != b.Created {
		return a.Created > b.Created
	}
	return a.Key < b.Key
}

// Attachment is an owner binding of an exact message to a task.
type Attachment struct {
	Message   Message `json:"message"`
	Cancelled bool    `json:"owner_cancelled"`
}

// messageActionsCached preserves exact routing while refusing unsafe terminal text.
func messageActionsCached(message Message, identities projectIdentityCache) []Action {
	if !validThread(message.Thread) || !validMessageID(message.ID) || hasControl(message.Root) || hasControl(message.Key) {
		return nil
	}
	return []Action{newProjectActionCached(identities, message.Root, message.Session, "", "Read exact thread", "amq", "thread", "--id", message.Thread, "--include-body", "--json")}
}

// CheckDecisionUsable reports why the owner cannot answer or overrule m:
// its decision block does not parse, disagrees with the message's envelope,
// or carries a repeated context key. Empty when the block is usable.
func CheckDecisionUsable(m Message) string {
	_, ok, why := readDecision(m)
	if ok {
		return ""
	}
	return why
}

// MessageFromEntry preserves the complete exported source facts. Root/session
// scope belongs to acquisition; the content itself remains immutable.
func MessageFromEntry(base, root, session string, entry thread.Entry, hash string) Message {
	return Message{Namespace: base, Copies: []MessageCopy{{Root: root, Session: session}}, Key: base + "#" + entry.ID, Root: root, Session: session, ID: entry.ID, Thread: entry.Thread, From: entry.From, To: entry.To, Subject: entry.Subject, Kind: entry.Kind, Body: entry.Body, Created: entry.Created, Priority: entry.Priority, Labels: entry.Labels, Refs: entry.Refs, ReplyTo: entry.ReplyTo, ReplyProject: entry.ReplyProject, FromProject: entry.FromProject, ReplyBy: entry.ReplyBy, NewsBy: entry.NewsBy, Notify: entry.Notify, Context: entry.Context, ContextError: entry.ContextError, EvidenceHash: hash}
}

type MessageDerived struct {
	Summary    string   `json:"summary"`
	BeadTokens []string `json:"bead_tokens"`
}

func derivedFromEntry(entry thread.Entry) *MessageDerived {
	text := entry.Subject + "\n" + entry.Body + "\n" + strings.Join(entry.Refs, "\n")
	// A non-nil pointer marks a persisted computation, even when the
	// summary and token slice are both empty.
	return &MessageDerived{Summary: Sentence(entry.Body), BeadTokens: BeadTokens(text)}
}

func (s Store) verifyMessage(ctx context.Context, messages map[string]Message, key string, entries map[string]thread.Entry) (Message, error) {
	resolved, ok := resolvePublicMessageKey(messages, key, s.labelKey)
	if !ok {
		return Message{}, (Snapshot{Messages: messages, labelKey: s.labelKey}).PublicMessageKeyError(key)
	}
	return s.verifyResolvedMessage(ctx, messages, resolved, key, entries)
}

// verifyResolvedMessage keeps the requested public ID in user-facing errors
// while using the exact private key for immutable evidence validation.
func (s Store) verifyResolvedMessage(ctx context.Context, messages map[string]Message, messageKey, key string, entries map[string]thread.Entry) (Message, error) {
	if err := readContextError(ctx, "reading message evidence"); err != nil {
		return Message{}, fmt.Errorf("message %s: %w", key, err)
	}
	message, ok := messages[messageKey]
	if !ok {
		return Message{}, fmt.Errorf("message not found: %s", key)
	}
	hash := message.EvidenceHash
	if len(hash) != 64 {
		return Message{}, fmt.Errorf("message evidence identity invalid: %s", key)
	}
	decoded, err := hex.DecodeString(hash)
	if err != nil || len(decoded) != sha256.Size {
		return Message{}, fmt.Errorf("message evidence identity invalid: %s", key)
	}
	entry, ok := entries[hash]
	if !ok {
		read, err := readEvidenceEntry(filepath.Join(s.Dir, "evidence", hash+".json"), hash, key)
		if err != nil {
			if readErr := readContextError(ctx, "reading the immutable evidence named by a row"); readErr != nil {
				return Message{}, fmt.Errorf("message %s: %w", key, readErr)
			}
			return Message{}, fmt.Errorf("message %s: %w", key, err)
		}
		entry = *read
		s.evidenceHold.keep(hash, read)
		if entries != nil {
			entries[hash] = entry
		}
	}
	return s.verifyEntry(message, entry, key)
}

func messageFromEvidence(base string, m Message, e thread.Entry, derive bool) Message {
	expected := MessageFromEntry(base, m.Root, m.Session, e, m.EvidenceHash)
	expected.Copies = m.Copies
	if derive {
		expected.Derived = derivedFromEntry(e)
	}
	return expected
}

func (s Store) verifyEntry(message Message, entry thread.Entry, key string) (Message, error) {
	expected := messageFromEvidence(s.BaseRoot, message, entry, true)
	metadata := message
	metadata.Body = ""
	expectedMetadata := expected
	expectedMetadata.Body = ""
	// Derived text is a cache, not evidence: an upgrade can change how it is
	// computed. The verified source above always supplies the fresh value.
	metadata.Derived, expectedMetadata.Derived = nil, nil
	if metadata.ReplyBy == "" {
		expectedMetadata.ReplyBy = ""
	}
	if metadata.NewsBy == "" {
		expectedMetadata.NewsBy = ""
	}
	if metadata.Notify == "" {
		expectedMetadata.Notify = ""
	}
	metadata.bodyReleased = false
	// Omitted maps and slices have the same stored encoding as empty ones.
	if len(metadata.Context) == len(expectedMetadata.Context) && len(metadata.Context) == 0 {
		metadata.Context, expectedMetadata.Context = nil, nil
	} else if !reflect.DeepEqual(metadata.Context, expectedMetadata.Context) {
		// Acquisitions can carry integer and json.Number values. Evidence
		// decoded from the wire uses float64 for the same JSON number.
		a, err := json.Marshal(metadata.Context)
		b, otherErr := json.Marshal(expectedMetadata.Context)
		if err == nil && otherErr == nil && bytes.Equal(a, b) {
			metadata.Context = expectedMetadata.Context
		}
	}
	if len(metadata.Labels) == 0 && len(expectedMetadata.Labels) == 0 {
		metadata.Labels, expectedMetadata.Labels = nil, nil
	}
	if len(metadata.Refs) == 0 && len(expectedMetadata.Refs) == 0 {
		metadata.Refs, expectedMetadata.Refs = nil, nil
	}
	if !reflect.DeepEqual(metadata, expectedMetadata) || (message.Body != "" && message.Body != entry.Body) {
		return Message{}, fmt.Errorf("message evidence does not match snapshot: %s", key)
	}
	// Share the verified strings with the acquisition while it is being published.
	expected.Subject = message.Subject
	if message.Body != "" {
		expected.Body = message.Body
	}
	return expected, nil
}

func (s Store) verifyMessages(ctx context.Context, state *Snapshot, verified map[string]Message) error {
	entries := map[string]thread.Entry{}
	for key, message := range state.Messages {
		if ctx.Err() != nil {
			return readContextError(ctx, "verifying the publication's evidence records")
		}
		if previous, ok := verified[key]; ok && sameVerifiedEvidence(message, previous) {
			previous.Copies = message.Copies
			state.Messages[key] = previous
			continue
		}
		expected, err := s.verifyMessage(ctx, state.Messages, key, entries)
		if err != nil {
			return err
		}
		state.Messages[key] = expected
	}
	return nil
}

// A view shares verified messages only within one projection. A writer
// holds hydrated messages and never installs a view accessor on its snapshot.
const evidenceReadWorkers = 32

type messageRead struct {
	value Message
	err   error
}

type messageSource struct {
	ctx        context.Context
	store      Store
	values     map[string]Message
	reads      map[string]messageRead
	publicKeys map[string]string
	err        error
}

func newMessageSource(ctx context.Context, store Store) *messageSource {
	return &messageSource{ctx: ctx, store: store, values: make(map[string]Message), reads: make(map[string]messageRead)}
}

func (s Snapshot) verifiedMessage(key string) Message {
	value, _ := s.verifiedMessageStatus(key)
	return value
}

// preload reads distinct messages concurrently. It only populates a cache;
// the existing render traversal consumes each result and chooses the first
// visible error, preserving the same order as serial verification.
func (s *messageSource) preload(snapshot Snapshot, keys []string) error {
	type preloadKey struct{ requested, raw string }
	pending := make([]preloadKey, 0, len(keys))
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		if key == "" || seen[key] {
			continue
		}
		raw, ok := snapshot.ResolvePublicMessageKey(key)
		if !ok {
			seen[key] = true
			if _, read := s.reads[key]; !read {
				s.reads[key] = messageRead{err: snapshot.PublicMessageKeyError(key)}
			}
			continue
		}
		if seen[raw] {
			continue
		}
		seen[key] = true
		seen[raw] = true
		if _, ok := s.values[raw]; !ok {
			if _, read := s.reads[raw]; !read {
				pending = append(pending, preloadKey{requested: key, raw: raw})
			}
		}
	}
	results := make([]messageRead, len(pending))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range evidenceReadWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				key := pending[i]
				results[i].value, results[i].err = s.store.verifyResolvedMessage(s.ctx, snapshot.Messages, key.raw, key.requested, nil)
			}
		}()
	}
	for i := range pending {
		select {
		case jobs <- i:
		case <-s.ctx.Done():
			close(jobs)
			wg.Wait()
			return readContextError(s.ctx, "reading message evidence")
		}
	}
	close(jobs)
	wg.Wait()
	for i, result := range results {
		if result.err == nil {
			s.values[pending[i].raw] = result.value
		} else {
			s.reads[pending[i].raw] = result
		}
	}
	return readContextError(s.ctx, "projecting the published board")
}

// verifiedMessageStatus distinguishes a legitimately empty body from a body
// that could not be verified. Views can retain already-validated metadata
// while withholding text whose evidence could not be read.
func (s Snapshot) verifiedMessageStatus(key string) (Message, bool) {
	requested := key
	source := s.evidence
	resolved, ok := s.ResolvePublicMessageKey(key)
	if !ok {
		if source != nil {
			if result, cached := source.reads[requested]; cached {
				source.err = result.err
			} else {
				source.err = s.PublicMessageKeyError(requested)
			}
		}
		return Message{}, false
	}
	key = resolved
	if source == nil {
		return s.Messages[key], true
	}
	if value, ok := source.values[key]; ok {
		return value, true
	}
	if source.err != nil {
		return Message{}, false
	}
	if result, ok := source.reads[key]; ok {
		source.err = result.err
		return Message{}, false
	}
	value, err := source.store.verifyResolvedMessage(source.ctx, s.Messages, key, requested, nil)
	if err != nil {
		source.err = err
		return Message{}, false
	}
	source.values[key] = value
	return value, true
}

func (s Snapshot) EvidenceError() error {
	if s.evidence == nil {
		return nil
	}
	if s.evidence.err != nil {
		return s.evidence.err
	}
	return readContextError(s.evidence.ctx, "projecting the published board")
}

// sameVerifiedEvidence compares the fields that the evidence proves.
// Copies belong to the acquisition, not to the evidence file. The body is
// absent on a stored reference and present in its previously verified value.
func sameVerifiedEvidence(message, verified Message) bool {
	if message.Body != "" && message.Body != verified.Body {
		return false
	}
	message.bodyReleased, verified.bodyReleased = false, false
	message.Body = ""
	verified.Body = ""
	message.Copies, verified.Copies = nil, nil
	if message.Derived == nil {
		verified.Derived = nil
	}
	return reflect.DeepEqual(message, verified)
}

// evidenceMemo weakly references the verified decode of an evidence file, keyed by path
// and validated by size, mtime, and file identity. The file name is its
// content hash and the file is written once by rename, so an unchanged stat
// means unchanged content; any change re-reads and re-hashes.
var evidenceMemo = struct {
	sync.Mutex
	m map[string]evidenceMemoEntry
	// pruneAt is the size at which entries whose decode is gone are removed.
	pruneAt int
}{m: map[string]evidenceMemoEntry{}, pruneAt: evidenceMemoFloor}

const evidenceMemoFloor = 8192

// pruneEvidenceMemo keeps the entries that a reader still holds, so the memo
// is bounded by the evidence in use. The caller holds the memo lock.
func pruneEvidenceMemo() {
	if len(evidenceMemo.m) < evidenceMemo.pruneAt {
		return
	}
	for path, held := range evidenceMemo.m {
		if held.entry.Value() == nil {
			delete(evidenceMemo.m, path)
		}
	}
	evidenceMemo.pruneAt = max(evidenceMemoFloor, 2*len(evidenceMemo.m))
}

// EvidenceHold keeps the decoded evidence of one rendering alive. The next
// rendering then checks each unchanged file with a stat and does not read,
// hash and decode it again. Replace the hold after each rendering: evidence
// that the new rendering did not use is released with the old hold.
type EvidenceHold struct {
	mu      sync.Mutex
	entries map[string]*thread.Entry
}

func NewEvidenceHold() *EvidenceHold { return &EvidenceHold{entries: map[string]*thread.Entry{}} }

func (h *EvidenceHold) keep(hash string, entry *thread.Entry) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.entries[hash] = entry
	h.mu.Unlock()
}

type evidenceMemoEntry struct {
	size  int64
	mtime time.Time
	id    string
	entry weak.Pointer[thread.Entry]
}

func readEvidenceEntry(path, hash, key string) (*thread.Entry, error) {
	var stat evidenceMemoEntry
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
		if id, idErr := fsq.StableFileIdentityInfo(info); idErr == nil {
			stat = evidenceMemoEntry{size: info.Size(), mtime: info.ModTime(), id: id}
			evidenceMemo.Lock()
			hit, ok := evidenceMemo.m[path]
			evidenceMemo.Unlock()
			if ok && hit.size == stat.size && hit.mtime.Equal(stat.mtime) && hit.id == stat.id {
				if e := hit.entry.Value(); e != nil {
					return e, nil
				}
			}
		}
	}
	data, err := readBounded(path, snapshotLimit)
	if err != nil {
		return nil, fmt.Errorf("message evidence recovery required: %w", err)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != hash {
		return nil, fmt.Errorf("message evidence hash mismatch: %s", key)
	}
	var entry thread.Entry
	if err = json.Unmarshal(data, &entry); err != nil {
		return nil, fmt.Errorf("message evidence unreadable: %w", err)
	}
	if stat.id != "" {
		evidenceMemo.Lock()
		pruneEvidenceMemo()
		evidenceMemo.m[path] = evidenceMemoEntry{size: stat.size, mtime: stat.mtime, id: stat.id, entry: weak.Make(&entry)}
		evidenceMemo.Unlock()
	}
	return &entry, nil
}

func (s Store) validateIdentity(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	actual, err := fsq.StableTreeIdentity(s.BaseRoot)
	if err != nil {
		return err
	}
	if actual != s.BaseRootID {
		return errors.New("AMQ base root identity changed; restart or recovery required")
	}
	return nil
}

func snapshotBytes(state *Snapshot) ([]byte, error) {
	published := *state
	published.Messages = make(map[string]Message, len(state.Messages))
	for key, message := range state.Messages {
		message.Body = ""
		published.Messages[key] = message
	}
	return json.Marshal(published)
}

func markCapacity(state *Snapshot, name, detail string) {
	for i := range state.Input.Results {
		if state.Input.Results[i].Name == name {
			r := &state.Input.Results[i].Result
			r.Status = StatusDegraded
			r.Detail = detail
			r.Coverage = Coverage{Unresolved: 1, Detail: detail}
			r.ObservedAt = time.Now().UTC()
			return
		}
	}
	state.Input.Results = append(state.Input.Results, NamedResult{Name: name, Result: Result{Status: StatusDegraded, Detail: detail, ObservedAt: time.Now().UTC(), Coverage: Coverage{Unresolved: 1, Detail: detail}}})
}

// writeFile atomically replaces rel below the store directory. The parent of
// the store directory is the trust anchor, so a symlink at the store
// directory or below it is refused.
func (s Store) writeFile(rel string, data []byte, perm os.FileMode) (string, error) {
	return fsq.WriteStateFile(filepath.Dir(s.Dir), filepath.Join(filepath.Base(s.Dir), rel), data, perm)
}
