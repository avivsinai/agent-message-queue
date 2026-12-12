package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/collect"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

type historyPublisher struct {
	merger *boardusage.HistoryMerger
	last   *boardusage.HistoryViewSnapshot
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
	fx, err := limitsEffects()
	if err != nil {
		return nil, err
	}
	return historyViewStore(fx)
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
	previous, previousErr := loadHistoryView(store)
	if previousErr != nil && p.last != nil {
		previous = p.last
	}
	p.last = previous
	req := limitsRequest(cfg, serveLimitsDeadline)
	req.Claude, req.Codex = collect.Claude{}, collect.Codex{}
	collect.Run(ctx, req, fx)
	if err := ctx.Err(); err != nil {
		return errors.Join(err, previousErr)
	}
	if p.merger == nil {
		p.merger = boardusage.NewHistoryMerger(store)
	}
	merge, mergeErr := p.merger.MergeListPrices(cfg.Prices)
	journal, journalErr := store.LoadJournal()
	var pass *edge.HistoryPass
	if journalErr == nil {
		pass = journal.History
	} else if previous != nil {
		pass = previous.Pass
	}
	if mergeErr != nil {
		if previous != nil {
			merge = previous.Merge
		} else {
			merge = boardusage.HistoryMerge{Buckets: []boardusage.HistoryBucket{}, Stats: boardusage.HistoryMergeStats{Pending: true}}
		}
	}
	if merge.Stats.Pending && !merge.Stats.CacheHit && previous != nil {
		merge.Buckets = previous.Merge.Buckets
		merge.Stats.CacheHit = previous.Merge.Buckets != nil
		merge.Stats.Rows = previous.Merge.Stats.Rows
	}
	at := fx.Clock().UTC()
	next := boardusage.HistoryViewSnapshot{Schema: boardusage.HistoryViewSchema, Merge: merge, Pass: pass,
		SourceTime: at, ErrorCodes: historyPublicationCodes(pass, mergeErr, journalErr, previousErr)}
	if historyViewUnchanged(previous, next) {
		attemptErr := recordHistoryPublishAttempt(store, journal, journalErr, at, nil)
		return errors.Join(previousErr, attemptErr)
	}
	data, writeErr := boardusage.EncodeHistoryView(next)
	if writeErr == nil {
		writeErr = store.SaveHistoryView(data)
	}
	if writeErr != nil {
		writeErr = fmt.Errorf("history view write: %w", writeErr)
	}
	// Preserve the verified journal contents, including its last pass. A
	// write failure records only a normalized code and never replaces data.
	attemptErr := recordHistoryPublishAttempt(store, journal, journalErr, at, writeErr)
	if writeErr == nil {
		p.last = &next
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
