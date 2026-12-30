package main

import (
	"context"
	"crypto/sha256"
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
	started         time.Time // of the child; it dates the collection attempt
	modelCostFilter *boardusage.HistoryResponseFilter
	hasLast         bool
	lastRawHash     [32]byte
	lastPriceHash   string
	lastSchema      int
	lastStats       boardusage.HistoryMergeStats
	lastCodes       []string
	merger          *boardusage.HistoryMerger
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

func (p *historyPublisher) mergeListPrices(merger *boardusage.HistoryMerger, prices boardusage.Prices) (boardusage.HistoryMerge, error) {
	if p.modelCostFilter == nil {
		return merger.MergeListPricesLocked(prices)
	}
	return merger.MergeListPricesWithResponsesLocked(prices, *p.modelCostFilter)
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
	collect.Run(ctx, req, fx)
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
	release, locked, lockErr := store.TryLock()
	if lockErr != nil {
		return fmt.Errorf("history lock: %w", lockErr)
	}
	if !locked {
		return boardusage.ErrHistoryBusy
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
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
	_, hasModelCostPublication := store.(modelCostHistoryPersistence)
	hasModelCostPublication = hasModelCostPublication && p.modelCostFilter != nil
	modelCostCurrent := !hasModelCostPublication
	if verifiedOnDisk && indexUnchanged && journalErr == nil {
		if hasModelCostPublication {
			_, modelCostCurrent, _ = readPublishedModelCostHistory(store, *p.modelCostFilter, priceHash)
		}
		pass := journal.History
		codes := historyPublicationCodes(pass, nil, nil, nil)
		if modelCostCurrent && slices.Equal(p.lastCodes, codes) {
			p.commitMerger(p.lastStats.Revision)
			return recordHistoryPublishAttempt(store, journal, nil, at, nil)
		}
	}

	var previous *boardusage.HistoryViewSnapshot
	var previousErr error
	var merge boardusage.HistoryMerge
	var mergeErr error
	var previousModelCostRows map[boardusage.SessionRef][]edge.HistoryLine
	previousModelCostOK := false
	if hasModelCostPublication && verifiedOnDisk && (!indexUnchanged || !modelCostCurrent) {
		document, rows, ok := readModelCostHistoryDocument(store, *p.modelCostFilter, priceHash)
		previousModelCostOK = ok && document.Revision == p.lastStats.Revision
		previousModelCostRows = rows
	}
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
	if verifiedOnDisk && indexUnchanged && modelCostCurrent {
		// Only error codes changed; the verified view on disk
		// already carries the exact list-priced merge for this index and price
		// table, so avoid rescanning history-v1 records.
		decodePrevious(viewBytes)
		if previous != nil && previousErr == nil {
			merge = previous.Merge
		} else {
			merge, mergeErr = p.mergeListPrices(boardusage.NewHistoryMerger(store), cfg.Prices)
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
		if verifiedOnDisk && spliceCapable && p.merger != nil && (!hasModelCostPublication || previousModelCostOK) {
			_, prepareErr = p.merger.PrepareIncrementalListPrices(cfg.Prices, p.lastStats.Revision)
		}
		if p.merger == nil {
			p.merger = boardusage.NewHistoryMerger(store)
		}
		if prepareErr == nil {
			merge, mergeErr = p.mergeListPrices(p.merger, cfg.Prices)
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
	publishModelCost := func() error {
		if modelCostCurrent || mergeErr != nil || merge.Responses == nil {
			return nil
		}
		history := modelCostHistoryFromMerge(merge)
		if merge.Delta != nil {
			if !previousModelCostOK {
				return errors.New("incremental model cost history has no verified previous rows")
			}
			for ref := range merge.Delta.Replaced {
				delete(previousModelCostRows, ref)
			}
			for ref, lines := range merge.Responses {
				previousModelCostRows[ref] = lines
			}
			history.rows = previousModelCostRows
		}
		err := publishModelCostHistory(store, history, *p.modelCostFilter, priceHash)
		if errors.Is(err, edge.ErrHistoryLimit) {
			log.Printf("amq-board: model cost history not published: %v; exact reads remain available", err)
			return nil
		}
		return err
	}
	if historyViewUnchanged(previous, next) {
		if viewReadErr == nil && viewFound && previousErr == nil && mergeErr == nil && priceErr == nil && !next.Merge.Stats.Pending {
			// The decoded view equals this merge, and existingRawHash is the
			// hash of the decoded bytes.
			p.setLast(existingRawHash, priceHash, next)
			p.commitMerger(next.Merge.Stats.Revision)
			p.save(store)
		}
		modelCostErr := publishModelCost()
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
			merge, mergeErr = p.mergeListPrices(p.merger, cfg.Prices)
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
	// Preserve the verified journal contents, including its last pass. A
	// write failure records only a normalized code and never replaces data.
	var modelCostErr error
	if writeErr == nil {
		modelCostErr = publishModelCost()
	}
	attemptErr := recordHistoryPublishAttempt(store, journal, journalErr, at, writeErr)
	if writeErr == nil && mergeErr == nil && priceErr == nil && !next.Merge.Stats.Pending {
		p.setLast(writtenHash, priceHash, next)
		p.commitMerger(next.Merge.Stats.Revision)
		p.save(store)
	}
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
