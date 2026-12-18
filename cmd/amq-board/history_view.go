package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/collect"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// historyPublisher tracks only compact metadata and the SHA-256 digest of the
// last verified view.json bytes so watch does not retain full HistoryBucket
// slices between periodic publishes.
type historyPublisher struct {
	hasLast       bool
	lastRawHash   [32]byte
	lastPriceHash string
	lastSchema    int
	lastStats     boardusage.HistoryMergeStats
	lastPass      *edge.HistoryPass
	lastCodes     []string
	merger        *boardusage.HistoryMerger
}

func cloneHistoryPass(pass *edge.HistoryPass) *edge.HistoryPass {
	if pass == nil {
		return nil
	}
	cp := *pass
	if pass.ErrorCodes != nil {
		cp.ErrorCodes = append([]string(nil), pass.ErrorCodes...)
	}
	return &cp
}

func (p *historyPublisher) setLast(rawHash [32]byte, priceHash string, snap boardusage.HistoryViewSnapshot) {
	p.hasLast = true
	p.lastRawHash = rawHash
	p.lastPriceHash = priceHash
	p.lastSchema = snap.Schema
	p.lastStats = snap.Merge.Stats
	p.lastPass = cloneHistoryPass(snap.Pass)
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
	if previous == nil || previous.Schema != next.Schema {
		return false
	}
	a, b := previous.Merge.Stats, next.Merge.Stats
	return a.Revision == b.Revision && a.Rows == b.Rows && a.Pending == b.Pending && a.More == b.More &&
		a.Full == b.Full && a.UnindexedFiles == b.UnindexedFiles &&
		reflect.DeepEqual(previous.Merge.Buckets, next.Merge.Buckets) && reflect.DeepEqual(previous.Pass, next.Pass) &&
		slices.Equal(previous.ErrorCodes, next.ErrorCodes)
}

// publishHistoryView runs one history-only collection and one merge, then
// atomically publishes their bounded derived view. It preserves the readable
// previous merge while the index is pending or a new merge cannot be built.
func (p *historyPublisher) publishHistoryView(ctx context.Context, cfg boardusage.Config, fx edge.Effects, store edge.HistoryViewPersistence) error {
	if len(cfg.Homes) == 0 {
		return nil
	}
	req := limitsRequest(cfg, serveLimitsDeadline)
	req.Claude, req.Codex = collect.Claude{}, collect.Codex{}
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
	// Every pass ends here: the published view holds the merged buckets, so a
	// merger kept for the next pass never also holds them.
	defer func() {
		if p.merger != nil {
			p.merger.ReleaseBuckets()
		}
	}()

	at := fx.Clock().UTC()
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
		if reflect.DeepEqual(p.lastPass, pass) && slices.Equal(p.lastCodes, codes) {
			p.commitMerger(p.lastStats.Revision)
			return recordHistoryPublishAttempt(store, journal, nil, at, nil)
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
		// Only pass metadata or error codes changed; the verified view on disk
		// already carries the exact list-priced merge for this index and price
		// table, so avoid rescanning history-v1 records.
		decodePrevious(viewBytes)
		if previous != nil && previousErr == nil {
			merge = previous.Merge
			// BucketCount is not persisted; restore it from the decoded view so
			// a later changed pass can splice against this idle-published view.
			// Keep the decoded buckets for the unchanged comparison; the
			// streaming writer discards them.
			merge.Stats.BucketCount = len(merge.Buckets)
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
	} else if previous != nil {
		pass = previous.Pass
	} else if verifiedOnDisk {
		pass = cloneHistoryPass(p.lastPass)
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
	// only needs to supply the digest and bucket count it last verified.
	if merge.Delta != nil {
		merge.Delta.PreviousRawHash = p.lastRawHash
		merge.Delta.WrittenBuckets = new(int)
	}
	if merge.Stats.Pending && !merge.Stats.CacheHit && previous != nil {
		merge.Buckets = previous.Merge.Buckets
		merge.Stats.CacheHit = previous.Merge.Buckets != nil
		merge.Stats.Rows = previous.Merge.Stats.Rows
	}
	next := boardusage.HistoryViewSnapshot{
		Schema:     boardusage.HistoryViewSchema,
		Merge:      merge,
		Pass:       pass,
		SourceTime: at,
		ErrorCodes: historyPublicationCodes(pass, mergeErr, journalErr, previousErr),
	}
	if historyViewUnchanged(previous, next) {
		if viewReadErr == nil && viewFound && previousErr == nil && mergeErr == nil && priceErr == nil && !next.Merge.Stats.Pending {
			// The decoded view equals this merge, and existingRawHash is the
			// hash of the decoded bytes.
			p.setLast(existingRawHash, priceHash, next)
			p.commitMerger(next.Merge.Stats.Revision)
		}
		attemptErr := recordHistoryPublishAttempt(store, journal, journalErr, at, nil)
		return errors.Join(previousErr, attemptErr)
	}
	previous = nil
	var writtenHash [32]byte
	var writeErr error
	var spliceWriteErr error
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
					spliceWriteErr = boardusage.SpliceHistoryView(w, old, next, *merge.Delta)
					return spliceWriteErr
				}
				return boardusage.WriteHistoryView(w, next)
			})
		}
		write(false)
		if writeErr != nil && merge.Delta != nil {
			// A failed callback never renames its temporary output. Rebuild the
			// complete bucket list under the same lock rather than publishing a
			// splice whose input or expected count was inconsistent.
			p.merger.ReleaseBuckets()
			merge, mergeErr = p.merger.MergeListPricesLocked(cfg.Prices)
			merge.Delta = nil
			if mergeErr == nil && merge.Delta != nil {
				mergeErr = errors.New("history view: splice fallback stayed incremental")
			}
			if mergeErr == nil && !verifiedOnDisk {
				// The ordinary publication path decodes an untrusted view for the
				// error state; this rare recovery path must preserve that contract.
				decodePrevious(nil)
				next.ErrorCodes = historyPublicationCodes(pass, nil, journalErr, previousErr)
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
	if spliceWriteErr != nil && writeErr == nil {
		// The fallback full view is durable and verified. The splice failure is
		// recorded in this view's recovery codes, not as a failed publication.
		spliceWriteErr = nil
	}
	if writeErr == nil && merge.Delta != nil && spliceWriteErr == nil && merge.Delta.WrittenBuckets != nil {
		next.Merge.Stats.BucketCount = *merge.Delta.WrittenBuckets
	}
	// Preserve the verified journal contents, including its last pass. A
	// write failure records only a normalized code and never replaces data.
	attemptErr := recordHistoryPublishAttempt(store, journal, journalErr, at, writeErr)
	if writeErr == nil && mergeErr == nil && priceErr == nil && !next.Merge.Stats.Pending {
		p.setLast(writtenHash, priceHash, next)
		p.commitMerger(next.Merge.Stats.Revision)
	}
	return errors.Join(writeErr, attemptErr, previousErr)
}

func recordHistoryPublishAttempt(store edge.HistoryViewPersistence, journal edge.Journal, journalErr error, at time.Time, writeErr error) error {
	if journalErr != nil {
		return journalErr
	}
	code := ""
	if writeErr != nil {
		code = "history_write"
	}
	journal.HistoryPublish = &edge.HistoryPublishAttempt{At: at.UTC(), ErrorCode: code}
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
