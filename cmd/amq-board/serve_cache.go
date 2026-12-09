package main

import (
	"context"
	"errors"
	"os"
	"reflect"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// serveSnapshot retains decoded facts and a model while their generation,
// clock bucket and configuration hold. Requests alone evaluate this cache;
// each new 60-second bucket projects the retained facts at the current time.
type serveSnapshot struct {
	store *board.Store
	now   func() time.Time

	probe board.GenerationMemo

	mu         sync.Mutex
	generation uint64
	bucket     int64
	cfg        board.Config
	state      board.Snapshot
	memo       *board.RequestMemo
	model      board.Model
	fresh      board.Freshness

	history            func() (edge.HistoryViewPersistence, error)
	historyOnce        sync.Once
	historyStore       edge.HistoryViewPersistence
	historyOpenErr     error
	historyChecked     bool
	historyStamp       historyViewStamp
	historySnapshot    *boardusage.HistoryViewSnapshot
	historyUnavailable bool
	historyProblem     string
}

type historyViewStamp struct {
	present     bool
	size, mtime int64
}

func (c *serveSnapshot) currentHistoryView() (edge.HistoryViewPersistence, historyViewStamp, error) {
	// Resolve the pinned machine-local store once. Later HTTP probes use only
	// its cheap view-file freshness check, not a second directory open/sync.
	c.historyOnce.Do(func() {
		if c.history != nil {
			c.historyStore, c.historyOpenErr = c.history()
		}
	})
	store := c.historyStore
	if c.historyOpenErr != nil {
		return nil, historyViewStamp{}, c.historyOpenErr
	}
	if store == nil {
		return nil, historyViewStamp{}, errors.New("history store unavailable")
	}
	size, mtime, err := store.StatHistoryView()
	if errors.Is(err, os.ErrNotExist) {
		return store, historyViewStamp{}, nil
	}
	if err != nil {
		return nil, historyViewStamp{}, err
	}
	return store, historyViewStamp{present: true, size: size, mtime: mtime}, nil
}

func (c *serveSnapshot) historyMatches() bool {
	if c.history == nil {
		return true
	}
	_, current, err := c.currentHistoryView()
	return err == nil && c.historyChecked && c.historyStamp == current
}

func (c *serveSnapshot) reportHistoryProblem(logf func(string, ...any), err error) {
	if err == nil {
		c.historyProblem = ""
		return
	}
	if text := err.Error(); text != c.historyProblem {
		c.historyProblem = text
		logf("history view not reloaded: %v", err)
	}
}

func requestFromServe(cache *serveSnapshot) func(board.Model) error {
	return func(model board.Model) error {
		now := cache.now()
		if !NeedsRequest(model, now) {
			return nil
		}
		return requestRefresh(cache.store, model.Generation, now)
	}
}
func serveBuilder(cache *serveSnapshot, now func() time.Time, logf func(string, ...any), stop func()) func(context.Context, board.FileConfig, bool) board.Model {
	return func(ctx context.Context, cfg board.FileConfig, _ bool) board.Model {
		cache.now = now
		return cache.load(ctx, cfg, logf, stop)
	}
}

// ready probes the publication even when a read occurs in the cached bucket.
// A failed probe cannot establish that retained bytes are current.
func (c *serveSnapshot) ready(ctx context.Context, cfg board.Config, generation uint64, bucket int64) bool {
	current, err := c.store.PublishedGeneration(ctx, &c.probe)
	if err != nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	at := c.now()
	fresh := c.store.Freshness()
	return current == generation && c.fresh == fresh && generation == c.generation && bucket == at.Unix()/int64(board.ServeEvery/time.Second) && bucket == c.bucket && reflect.DeepEqual(cfg, c.cfg) && c.historyMatches()
}

func (c *serveSnapshot) load(ctx context.Context, cfg board.FileConfig, logf func(string, ...any), stop func()) board.Model {
	at := c.now()
	bucket := at.Unix() / int64(board.ServeEvery/time.Second)
	c.mu.Lock()
	defer c.mu.Unlock()
	generation, probeErr := c.store.PublishedGeneration(ctx, &c.probe)
	fresh := c.store.Freshness()
	// History uses a separate failure flag, never the plan-facts error.
	if probeErr == nil && generation == c.generation && bucket == c.bucket && reflect.DeepEqual(cfg.Board, c.cfg) && fresh == c.fresh && c.historyMatches() {
		return c.model
	}
	state, err := c.state, error(nil)
	if c.state.Schema == "" || probeErr != nil || generation != c.generation {
		state, err = c.store.ReadView(ctx)
		if err == nil {
			c.memo = board.NewRequestMemo()
		}
	}
	if err != nil {
		state = c.state
		if probeErr != nil {
			err = errors.Join(probeErr, err)
		}
		logf("snapshot not reloaded: %v", err)
		if errors.Is(err, board.ErrProjectChanged) {
			stop()
		}
	} else if probeErr != nil {
		logf("snapshot generation not probed: %v", probeErr)
		if errors.Is(probeErr, board.ErrProjectChanged) {
			stop()
		}
	}
	retained := state
	state = state.ViewContext(ctx)
	model := state.ProjectFreshCached(cfg.Board, at, version, fresh, c.memo)
	if evidenceErr := state.FillModel(ctx, &model, true); evidenceErr != nil {
		model = c.model // Serve only a previously verified model after a failed refresh.
		logf("snapshot evidence not revalidated: %v", evidenceErr)
		err = evidenceErr
	}
	if c.history != nil {
		store, stamp, historyErr := c.currentHistoryView()
		var snapshot *boardusage.HistoryViewSnapshot
		if historyErr == nil {
			snapshot, historyErr = loadHistoryView(store)
		}
		// Keep the last verified document when a later read fails. A missing
		// document without an error remains a distinct, empty reading state.
		if historyErr == nil {
			c.historySnapshot = snapshot
		}
		c.historyUnavailable = historyErr != nil
		c.historyChecked = store != nil
		c.historyStamp = stamp
		c.reportHistoryProblem(logf, historyErr)
	}
	if err != nil {
		// A degraded answer is not a cached generation. The probe must not
		// retain its error bytes once the publication recovers; force the
		// next request to reload instead of serving the degraded page.
		c.generation = 0
		model.Sources = append(model.Sources, board.SourceView{Name: "board-state", Status: board.StatusDegraded, Partial: true, Detail: "Published snapshot could not be reloaded: " + err.Error()})
	} else {
		c.state, c.cfg = retained, cfg.Board
		c.fresh = fresh
		if probeErr == nil {
			c.generation, c.bucket, c.model = generation, bucket, model
		}
	}
	return model
}
