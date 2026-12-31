package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"reflect"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/collect"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// historyPublisher runs one history pass. Its fields describe the view the
// last pass published: the digest of the view.json bytes and what the next
// merge needs to stay incremental. restore and save carry them between
// processes.
type historyPublisher struct {
	started       time.Time         // of the child; it dates the collection attempt
	collectBy     time.Time         // the end of the collection; zero leaves it to the context
	modelCost     *modelCostRequest // nil publishes no usage answer
	hasLast       bool
	lastRawHash   [32]byte
	lastPriceHash string
	lastSchema    int
	lastStats     boardusage.HistoryMergeStats
	lastCodes     []string
	merger        *boardusage.HistoryMerger
}

func (p *historyPublisher) setLast(rawHash [32]byte, priceHash string, snap boardusage.HistoryViewSnapshot) {
	p.hasLast = true
	p.lastRawHash = rawHash
	p.lastPriceHash = priceHash
	p.lastSchema = snap.Schema
	p.lastStats = snap.Merge.Stats
	p.lastCodes = append([]string(nil), snap.ErrorCodes...)
}

// commitMerger tells the kept merger that the view of revision is verified on
// disk. A merger that holds no retained state for revision cannot start an
// incremental merge, so the publisher drops it.
func (p *historyPublisher) commitMerger(revision uint64) {
	if p.merger != nil && !p.merger.Commit(revision) {
		p.merger = nil
	}
}

func (p *historyPublisher) indexMatchesLast(index edge.HistoryIndex, priceHash string) bool {
	return p.hasLast &&
		!p.lastStats.Pending &&
		p.lastSchema == boardusage.HistoryViewSchema &&
		p.lastPriceHash == priceHash &&
		p.lastStats.Revision == index.Revision &&
		p.lastStats.More == index.More &&
		p.lastStats.Full == index.Full &&
		p.lastStats.UnindexedFiles == index.UnindexedFiles
}

func historyViewStore(fx edge.Effects) (edge.HistoryViewPersistence, error) {
	provider, ok := fx.Store.(edge.HistoryProvider)
	if !ok {
		return nil, errors.New("history provider unavailable")
	}
	store, err := provider.History()
	if err != nil {
		return nil, errors.New("history store unavailable")
	}
	view, ok := store.(edge.HistoryViewPersistence)
	if !ok {
		return nil, errors.New("history view store unavailable")
	}
	return view, nil
}

func readHistoryViewStore() (edge.HistoryViewPersistence, error) {
	store, err := usagecache.OpenReadOnly()
	if err != nil {
		return nil, err
	}
	return historyViewStore(edge.Effects{Store: store})
}

func loadHistoryView(store edge.HistoryViewPersistence) (*boardusage.HistoryViewSnapshot, error) {
	data, found, err := store.LoadHistoryView()
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	view, err := boardusage.DecodeHistoryView(data)
	if err != nil {
		return nil, errors.New("history view is invalid")
	}
	return &view, nil
}

func historyPublicationCodes(pass *edge.HistoryPass, mergeErr, journalErr, viewErr error) []string {
	seen := map[string]bool{}
	if pass != nil && pass.State == "failed" {
		for _, code := range pass.ErrorCodes {
			seen[code] = true
		}
	}
	if mergeErr != nil {
		seen["merge_error"] = true
	}
	if journalErr != nil {
		seen["collection_error"] = true
	}
	if viewErr != nil {
		seen["history_recovered"] = true
	}
	codes := make([]string, 0, len(seen))
	for code := range seen {
		codes = append(codes, code)
	}
	slices.Sort(codes)
	return codes
}

func historyViewUnchanged(previous *boardusage.HistoryViewSnapshot, next boardusage.HistoryViewSnapshot) bool {
	if previous == nil || previous.Schema != next.Schema || previous.HasLegacyPass {
		return false
	}
	a, b := previous.Merge.Stats, next.Merge.Stats
	return a.Revision == b.Revision && a.Rows == b.Rows && a.Pending == b.Pending && a.More == b.More &&
		a.Full == b.Full && a.UnindexedFiles == b.UnindexedFiles &&
		reflect.DeepEqual(previous.Merge.Buckets, next.Merge.Buckets) &&
		slices.Equal(previous.ErrorCodes, next.ErrorCodes)
}

// historyLockRetry is the pause between two attempts to take the history lock.
const historyLockRetry = 100 * time.Millisecond

// lockHistory waits for the history lock until ctx ends. One lock serves all
// projects of this machine, and a pass of another project holds it for the time
// of its collection or its merge.
func lockHistory(ctx context.Context, store edge.HistoryPersistence) (func(), error) {
	for {
		release, locked, err := store.TryLock()
		if err != nil {
			return nil, fmt.Errorf("history lock: %w", err)
		}
		if locked {
			return release, nil
		}
		select {
		case <-ctx.Done():
			holder := "another process"
			if named, ok := store.(interface{ LockHolder() string }); ok {
				holder = named.LockHolder()
			}
			return nil, fmt.Errorf("%w: %s held it until the time of this pass ended; the next pass tries again", boardusage.ErrHistoryBusy, holder)
		case <-time.After(historyLockRetry):
		}
	}
}

// publishModelCost stores the usage answer of the project of this pass. It
// follows a merge of the present index, whose state names the few records that
// hold those conversations. The caller holds the history lock.
func (p *historyPublisher) publishModelCost(store edge.HistoryPersistence, prices boardusage.Prices, pass *edge.HistoryPass) error {
	persistence, ok := store.(modelCostHistoryPersistence)
	if !ok || p.modelCost == nil || pass == nil {
		return nil
	}
	merger := p.merger
	if merger == nil {
		merger = boardusage.NewHistoryMerger(store)
	}
	merge, err := merger.ResponsesLocked(prices, p.modelCost.filter)
	if err != nil {
		return fmt.Errorf("task cost history: %w", err)
	}
	if merge.Stats.Pending {
		return nil
	}
	history := modelCostHistoryFromMerge(merge)
	data, err := json.Marshal(newModelCostHistoryDocument(p.modelCost.filter, history.rows, pass.StartedAt, history.partial || modelCostHistoryPassIncomplete(pass)))
	if err == nil {
		err = persistence.SaveModelCostHistory(p.modelCost.project, data)
	}
	if err != nil {
		return fmt.Errorf("task cost history: %w", err)
	}
	return nil
}

// publishHistoryView runs one history-only collection and one merge, then
// atomically publishes their bounded derived view. It preserves the readable
// previous merge while the index is pending or a new merge cannot be built.
func (p *historyPublisher) publishHistoryView(ctx context.Context, cfg boardusage.Config, fx edge.Effects, store edge.HistoryViewPersistence) error {
	if len(cfg.Homes) == 0 {
		return nil
	}
	req := limitsRequest(cfg, transcriptHistoryDeadline/2)
	req.Claude, req.Codex = collect.Claude{}, collect.Codex{}
	// Both the attempt and the watch's interval count from the start of a
	// child, so a slow usage read does not make the next child skip its turn.
	// A child skips it when another board on this machine collected in between.
	req.Interval = transcriptInterval
	req.History.Started = p.started
	collectCtx, stopCollect := ctx, context.CancelFunc(func() {})
	if !p.collectBy.IsZero() {
		collectCtx, stopCollect = context.WithDeadline(ctx, p.collectBy)
	}
	collect.Run(collectCtx, req, fx)
	stopCollect()
	// A collection that used all its time saved what it read, and its journal
	// says so. Only the end of the whole pass stops the publication.
	if err := ctx.Err(); err != nil {
		var previousErr error
		viewBytes, viewFound, viewReadErr := store.LoadHistoryView()
		if viewReadErr != nil {
			previousErr = viewReadErr
		} else if viewFound && (!p.hasLast || sha256.Sum256(viewBytes) != p.lastRawHash) {
			if _, decodeErr := boardusage.DecodeHistoryView(viewBytes); decodeErr != nil {
				previousErr = errors.New("history view is invalid")
			}
		}
		return errors.Join(err, previousErr)
	}

	// Serialize the entire read/verify/merge/view-save/journal-update sequence
	// under the history store lock so a concurrent collector or publisher cannot
	// be overwritten with stale journal state or fallback view bytes.
	release, err := lockHistory(ctx, store)
	if err != nil {
		return err
	}
	defer release()
	p.restore(store)

	at := fx.Clock().UTC()
	if temps, ok := store.(interface{ RemoveStaleTemps(time.Time) error }); ok {
		if err := temps.RemoveStaleTemps(at); err != nil {
			log.Printf("amq-board: old temporary history files not removed: %v", err)
		}
	}
	var viewBytes []byte
	var existingRawHash [32]byte
	var viewFound bool
	var viewReadErr error
	if hasher, ok := store.(interface {
		HashHistoryView() ([32]byte, bool, error)
	}); ok {
		existingRawHash, viewFound, viewReadErr = hasher.HashHistoryView()
	} else {
		viewBytes, viewFound, viewReadErr = store.LoadHistoryView()
		if viewReadErr == nil && viewFound {
			existingRawHash = sha256.Sum256(viewBytes)
		}
	}
	verifiedOnDisk := viewReadErr == nil && viewFound && p.hasLast && existingRawHash == p.lastRawHash
	journal, journalErr := store.LoadJournal()
	priceHash, priceErr := boardusage.HistoryPriceHash(cfg.Prices)
	var indexUnchanged bool
	{
		var index edge.HistoryIndex
		var indexErr error
		if metaLoader, ok := store.(interface {
			LoadIndexMeta() (edge.HistoryIndex, error)
		}); ok {
			index, indexErr = metaLoader.LoadIndexMeta()
		} else {
			index, indexErr = store.LoadIndex()
		}
		// Verify on-disk view.json bytes against our last published digest before
		// reusing any cached merge metadata so missing, corrupt, or externally
		// replaced views are always detected and repaired.
		indexUnchanged = indexErr == nil && priceErr == nil && p.indexMatchesLast(index, priceHash)
	}
	if verifiedOnDisk && indexUnchanged && journalErr == nil {
		pass := journal.History
		codes := historyPublicationCodes(pass, nil, nil, nil)
		if slices.Equal(p.lastCodes, codes) {
			p.commitMerger(p.lastStats.Revision)
			modelCostErr := p.publishModelCost(store, cfg.Prices, pass)
			return errors.Join(recordHistoryPublishAttempt(store, journal, nil, at, nil), modelCostErr)
		}
	}

	var previous *boardusage.HistoryViewSnapshot
	var previousErr error
	var merge boardusage.HistoryMerge
	var mergeErr error
	decodePrevious := func(raw []byte) {
		if viewReadErr != nil {
			previousErr = viewReadErr
			return
		}
		if !viewFound {
			return
		}
		if raw == nil {
			var found bool
			raw, found, viewReadErr = store.LoadHistoryView()
			if viewReadErr != nil {
				previousErr = viewReadErr
				return
			}
			if !found {
				viewFound = false
				return
			}
			existingRawHash = sha256.Sum256(raw)
			// The reloaded bytes are the ones decoded; they are verified only
			// if they still match the last published view.
			verifiedOnDisk = verifiedOnDisk && existingRawHash == p.lastRawHash
		}
		decoded, err := boardusage.DecodeHistoryView(raw)
		if err != nil {
			previousErr = errors.New("history view is invalid")
		} else {
			previous = &decoded
		}
	}
	if verifiedOnDisk && indexUnchanged {
		// Only error codes changed; the verified view on disk
		// already carries the exact list-priced merge for this index and price
		// table, so avoid rescanning history-v1 records.
		decodePrevious(viewBytes)
		if previous != nil && previousErr == nil {
			merge = previous.Merge
		} else {
			merge, mergeErr = boardusage.NewHistoryMerger(store).MergeListPricesLocked(cfg.Prices)
		}
	} else {
		// Only a hash-verified previous view can supply unchanged buckets, and
		// only a store that can reopen and stream its view can splice. Other
		// stores take the full-write path instead of an unsupported delta.
		_, canStream := store.(interface {
			SaveHistoryViewStream(func(io.Writer) error) ([32]byte, error)
		})
		_, canOpen := store.(interface {
			OpenHistoryView() (io.ReadCloser, error)
		})
		spliceCapable := canStream && canOpen
		var prepareErr error
		if verifiedOnDisk && spliceCapable && p.merger != nil {
			_, prepareErr = p.merger.PrepareIncrementalListPrices(cfg.Prices, p.lastStats.Revision)
		}
		if p.merger == nil {
			p.merger = boardusage.NewHistoryMerger(store)
		}
		if prepareErr == nil {
			merge, mergeErr = p.merger.MergeListPricesLocked(cfg.Prices)
		} else {
			mergeErr = prepareErr
		}
		// When the on-disk view is hash-verified against our last published
		// view and the new merge succeeded at a different revision, the old
		// view cannot be corrupt or unchanged, so skip decoding it.
		if previous == nil && (!verifiedOnDisk || mergeErr != nil || merge.Stats.Pending || p.lastStats.Revision == merge.Stats.Revision) {
			decodePrevious(nil)
		}
	}

	var pass *edge.HistoryPass
	if journalErr == nil {
		pass = journal.History
	}
	if mergeErr != nil {
		// A failed merge has no verified result to carry into a later pass.
		p.merger = nil
		if previous != nil {
			merge = previous.Merge
		} else {
			merge = boardusage.HistoryMerge{Buckets: []boardusage.HistoryBucket{}, Stats: boardusage.HistoryMergeStats{Pending: true}}
		}
	}
	// SpliceHistoryView verifies the reopened source itself, so the publisher
	// only needs to supply the digest it last verified.
	if merge.Delta != nil {
		merge.Delta.PreviousRawHash = p.lastRawHash
	}
	if merge.Stats.Pending && !merge.Stats.CacheHit && previous != nil {
		merge.Buckets = previous.Merge.Buckets
		merge.Stats.CacheHit = previous.Merge.Buckets != nil
		merge.Stats.Rows = previous.Merge.Stats.Rows
	}
	next := boardusage.HistoryViewSnapshot{
		Schema:     boardusage.HistoryViewSchema,
		Merge:      merge,
		SourceTime: at,
		ErrorCodes: historyPublicationCodes(pass, mergeErr, journalErr, previousErr),
	}
	// The answer goes before the journal record: a served page reads both again
	// when that record changes.
	var modelCostErr error
	if historyViewUnchanged(previous, next) {
		if viewReadErr == nil && viewFound && previousErr == nil && mergeErr == nil && priceErr == nil && !next.Merge.Stats.Pending {
			// The decoded view equals this merge, and existingRawHash is the
			// hash of the decoded bytes.
			p.setLast(existingRawHash, priceHash, next)
			p.commitMerger(next.Merge.Stats.Revision)
			p.save(store)
			modelCostErr = p.publishModelCost(store, cfg.Prices, pass)
		}
		attemptErr := recordHistoryPublishAttempt(store, journal, journalErr, at, nil)
		return errors.Join(previousErr, attemptErr, modelCostErr)
	}
	previous = nil
	var writtenHash [32]byte
	var writeErr error
	if streamer, ok := store.(interface {
		SaveHistoryViewStream(func(io.Writer) error) ([32]byte, error)
	}); ok {
		write := func(full bool) {
			writtenHash, writeErr = streamer.SaveHistoryViewStream(func(w io.Writer) error {
				if merge.Delta != nil && !full {
					opener, ok := store.(interface {
						OpenHistoryView() (io.ReadCloser, error)
					})
					if !ok {
						return errors.New("history view: splice source unavailable")
					}
					old, err := opener.OpenHistoryView()
					if err != nil {
						return err
					}
					defer func() { _ = old.Close() }()
					return boardusage.SpliceHistoryView(w, old, next, *merge.Delta)
				}
				return boardusage.WriteHistoryView(w, next)
			})
		}
		write(false)
		if writeErr != nil && merge.Delta != nil {
			// A failed callback never renames its temporary output. Rebuild the
			// complete bucket list under the same lock rather than publishing a
			// splice whose input or expected count was inconsistent. A delta
			// requires a hash-verified previous view at a different revision, so
			// the full fallback never needs to re-decode the previous view.
			p.merger.ReleaseBuckets()
			merge, mergeErr = p.merger.MergeListPricesLocked(cfg.Prices)
			merge.Delta = nil
			if mergeErr == nil && merge.Delta != nil {
				mergeErr = errors.New("history view: splice fallback stayed incremental")
			}
			if mergeErr == nil {
				next.Merge = merge
				next.ErrorCodes = historyPublicationCodes(pass, nil, journalErr, errors.New("history view splice fallback"))
				write(true)
			}
		}
		merge.Buckets = nil
		next.Merge.Buckets = nil
	} else {
		var data []byte
		data, writeErr = boardusage.EncodeHistoryView(next)
		merge.Buckets = nil
		next.Merge.Buckets = nil
		if writeErr == nil {
			writeErr = store.SaveHistoryView(data)
		}
		if writeErr == nil {
			writtenHash = sha256.Sum256(data)
		}
	}
	if writeErr != nil {
		// The merge may have completed, but its bytes were not durably written.
		p.merger = nil
		writeErr = fmt.Errorf("history view write: %w", writeErr)
	}
	if writeErr == nil && mergeErr == nil && priceErr == nil && !next.Merge.Stats.Pending {
		p.setLast(writtenHash, priceHash, next)
		p.commitMerger(next.Merge.Stats.Revision)
		p.save(store)
		modelCostErr = p.publishModelCost(store, cfg.Prices, pass)
	}
	// Preserve the verified journal contents, including its last pass. A
	// write failure records only a normalized code and never replaces data.
	attemptErr := recordHistoryPublishAttempt(store, journal, journalErr, at, writeErr)
	return errors.Join(writeErr, attemptErr, previousErr, modelCostErr)
}

func recordHistoryPublishAttempt(store edge.HistoryViewPersistence, journal edge.Journal, journalErr error, at time.Time, writeErr error) error {
	if journalErr != nil {
		return journalErr
	}
	attempt := &edge.HistoryPublishAttempt{At: at.UTC()}
	if writeErr != nil {
		attempt.ErrorCode = "history_write"
		if prev := journal.HistoryPublish; prev != nil {
			if prev.ErrorCode == "" && !prev.At.IsZero() {
				verified := prev.At.UTC()
				attempt.VerifiedAt = &verified
			} else if prev.VerifiedAt != nil && !prev.VerifiedAt.IsZero() {
				verified := prev.VerifiedAt.UTC()
				attempt.VerifiedAt = &verified
			}
		}
	}
	journal.HistoryPublish = attempt
	if err := store.SaveJournal(journal); err != nil {
		return fmt.Errorf("history publication journal: %w", err)
	}
	return nil
}

// applyHistoryView attaches only a verified local document. Missing data is
// a reading state, not a complete zero. HTTP never reads source transcripts.
// Exact task costs use compact history records and the last good price config.
func applyHistoryView(model board.Model, snapshot *boardusage.HistoryViewSnapshot, err error) board.Model {
	enabled := model.UsageState != board.UsageOff
	if err != nil {
		if snapshot != nil {
			model = board.WithMachineHistorySnapshot(model, snapshot)
		}
		return board.WithMachineHistoryStatus(model, enabled, true)
	}
	if snapshot == nil {
		return board.WithMachineHistoryStatus(model, enabled, false)
	}
	return board.WithMachineHistorySnapshot(model, snapshot)
}

// withSavedHistory attaches the saved history view to a one-shot read's model.
// A failed read is a state of the model, so every face already names it.
func withSavedHistory(model board.Model) board.Model {
	model, _ = (&serveSnapshot{history: readHistoryViewStore}).attachSavedHistory(model)
	return model
}
