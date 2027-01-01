package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"os"
	"reflect"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// reloadFailedDetail is the released public reason of a failed snapshot
// reload in model.json and pane.json. The page does not show it: Health says
// the board snapshot could not be read, and the footer says "Could not load
// new data".
const reloadFailedDetail = "Published snapshot could not be reloaded"

// serveSnapshot retains the current rendered model and small read caches.
// Each changed generation, owner revision or clock bucket reads the published
// facts on demand; those facts are released when the projection returns. Only
// the decoded message bodies stay, in evidence.
type serveSnapshot struct {
	store *board.Store
	now   func() time.Time

	probe board.GenerationMemo

	mu               sync.Mutex
	generation       uint64
	bucket           int64
	cfg              board.Config
	model            board.Model
	fresh            board.Freshness
	ownerRevision    string
	followedRevision string
	followedKey      string
	// evidence holds the decoded message bodies of the last good load, so the
	// next load reads only the files of new messages.
	evidence *board.EvidenceHold

	history              func() (edge.HistoryViewPersistence, error)
	historyStore         edge.HistoryViewPersistence
	historyChecked       bool
	historyStamp         historyViewStamp
	historyJournalStamp  historyViewStamp
	historyDocumentValid bool
	historyPublication   *edge.HistoryPublishAttempt
	historyPass          *edge.HistoryPass
	historyVerifiedAt    time.Time
	historySnapshot      *boardusage.HistoryViewSnapshot
	historyUnavailable   bool
	remote               []board.RemoteUsage
	remoteStamp          historyViewStamp
	historyProblem       string

	retroDir     string
	retro        *retroScheduler
	retroRunner  retroScheduleRunner
	retroWarning string
	// skipRetro lets background sync reuse the projection without running
	// the scheduler that the acquisition pass already owns.
	skipRetro bool
	// storedCopy retains only the verified public facts when message evidence
	// is degraded; the ordinary serve fallback remains unchanged.
	storedCopy bool

	collector        *serveCollector
	collectorStopped bool
}

type historyViewStamp struct {
	present     bool
	size, mtime int64
}

func (c *serveSnapshot) currentHistoryView() (edge.HistoryViewPersistence, historyViewStamp, error) {
	// Retain a successful open. ready/load already hold c.mu, so a transient
	// failure returns here and the next probe can try opening it again.
	store := c.historyStore
	if store == nil && c.history != nil {
		var err error
		store, err = c.history()
		if err != nil {
			return nil, historyViewStamp{}, err
		}
		c.historyStore = store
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

func historyPublicationStamp(store edge.HistoryViewPersistence) (historyViewStamp, error) {
	if store == nil {
		return historyViewStamp{}, nil
	}
	size, mtime, err := store.StatHistoryJournal()
	if errors.Is(err, os.ErrNotExist) {
		return historyViewStamp{}, nil
	}
	if err != nil {
		return historyViewStamp{}, err
	}
	return historyViewStamp{present: true, size: size, mtime: mtime}, nil
}

func readHistoryJournal(store edge.HistoryViewPersistence) (edge.Journal, error) {
	if store == nil {
		return edge.Journal{}, nil
	}
	return store.LoadJournal()
}

func (c *serveSnapshot) historyMatches() bool {
	if c.history == nil {
		return true
	}
	store, current, err := c.currentHistoryView()
	if err != nil {
		return false
	}
	publication, err := historyPublicationStamp(store)
	return err == nil && c.historyChecked && c.historyStamp == current && c.historyJournalStamp == publication && c.remoteStamp == remoteUsageStamp(store)
}

func (c *serveSnapshot) reportHistoryProblem(logf func(string, ...any), err error) {
	if err == nil {
		c.historyProblem = ""
		return
	}
	if text := err.Error(); text != c.historyProblem {
		c.historyProblem = text
		log.Printf("amq-board: history view reload: %q", err.Error())
		logf("%s", board.PublicCommandDetail("history view not reloaded", err))
	}
}

func logSnapshotProbe(logf func(string, ...any), err error) {
	log.Printf("amq-board: snapshot generation probe: %q", err.Error())
	logf("%s", board.PublicCommandDetail("snapshot generation not probed", err))
}

func logSnapshotEvidence(logf func(string, ...any), err error) {
	log.Printf("amq-board: snapshot evidence: %q", err.Error())
	logf("%s", board.PublicCommandDetail("snapshot evidence not revalidated", err))
}

func ownerOverlayRevision(revision string, degraded bool) string {
	if revision == "" && !degraded {
		return ""
	}
	if degraded {
		revision += "\x00degraded"
	}
	sum := sha256.Sum256([]byte(revision))
	return hex.EncodeToString(sum[:])
}

func newServeSnapshot(store *board.Store, dir, amq string, collector *serveCollector) *serveSnapshot {
	return &serveSnapshot{store: store, now: time.Now, history: readHistoryViewStore, retroDir: dir, retroRunner: execRunner{amqExe: amq}, collector: collector}
}

func serveBuilder(cache *serveSnapshot, now func() time.Time, logf func(string, ...any), stop func()) func(context.Context, board.FileConfig) board.Model {
	return func(ctx context.Context, cfg board.FileConfig) board.Model {
		cache.now = now
		stopped := cache.collector != nil && cache.collector.isStopped()
		model := cache.load(ctx, cfg, logf, stop)
		cache.collectorStopped = stopped
		if stopped {
			model.Sources = append(model.Sources, board.SourceView{Name: "board-collector", Status: board.StatusDegraded, ReadFailed: true, Detail: collectorStoppedDetail})
		}
		return model
	}
}

// ready probes the publication even when a read occurs in the cached bucket.
// A failed probe cannot establish that retained bytes are current.
func (c *serveSnapshot) ready(ctx context.Context, cfg board.Config, generation uint64, bucket int64) bool {
	stopped := c.collector != nil && c.collector.isStopped()
	current, err := c.store.PublishedGeneration(ctx, &c.probe)
	if err != nil {
		return false
	}
	ownerRevision, err := c.store.OwnerInstructionStateRevision()
	if err != nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	at := c.now()
	fresh := c.store.Freshness()
	followedRev := c.store.FollowedRevision()
	return stopped == c.collectorStopped && current == generation && c.fresh == fresh && ownerRevision == c.ownerRevision && followedRev == c.followedRevision && generation == c.generation && bucket == at.Unix()/int64(board.ServeEvery/time.Second) && bucket == c.bucket && reflect.DeepEqual(cfg, c.cfg) && c.historyMatches()
}

type savedHistory struct {
	store       edge.HistoryViewPersistence
	stamp       historyViewStamp
	snapshot    *boardusage.HistoryViewSnapshot // the last good view when docErr is set
	publication *edge.HistoryPublishAttempt
	docErr      error // of the view
	journalErr  error
}

// readSavedHistory joins the saved history view with its collection journal,
// which dates the last check of a view that did not change. It only reads: it
// starts no collection and writes nothing.
func (c *serveSnapshot) readSavedHistory() savedHistory {
	store, stamp, docErr := c.currentHistoryView()
	if errors.Is(docErr, os.ErrNotExist) {
		// No usage store exists before the first collection. That is an empty
		// reading state, not a failed read.
		docErr = nil
	}
	var snapshot *boardusage.HistoryViewSnapshot
	if docErr == nil && c.historyChecked && c.historyDocumentValid && stamp == c.historyStamp {
		snapshot = c.historySnapshot
	} else if docErr == nil && store != nil {
		snapshot, docErr = loadHistoryView(store)
	}
	c.historyDocumentValid = docErr == nil && store != nil
	// Keep the last verified document when a later read fails. A missing
	// document without an error remains a distinct, empty reading state.
	if docErr == nil {
		c.historySnapshot = snapshot
		if snapshot == nil {
			c.historyVerifiedAt = time.Time{}
		}
	}
	if docErr != nil && snapshot == nil {
		snapshot = c.historySnapshot
		if snapshot == nil {
			snapshot = c.model.MachineHistoryData
		}
	}
	journal, publicationErr := readHistoryJournal(store)
	var publication *edge.HistoryPublishAttempt
	var pass *edge.HistoryPass
	if publicationErr == nil && store != nil {
		publication = journal.HistoryPublish
		pass = journal.History
		c.historyPublication = publication
		c.historyPass = pass
	} else {
		publication = c.historyPublication
		pass = c.historyPass
	}
	if docErr == nil && publicationErr == nil && snapshot != nil && store != nil && publication != nil {
		if publication.ErrorCode == "" {
			c.historyVerifiedAt = publication.At
		} else if publication.VerifiedAt != nil {
			c.historyVerifiedAt = *publication.VerifiedAt
		}
	}
	if snapshot != nil && (pass != nil || (!c.historyVerifiedAt.IsZero() && c.historyVerifiedAt.After(snapshot.SourceTime))) {
		joined := *snapshot
		if pass != nil {
			joined.Pass = pass
		}
		if !c.historyVerifiedAt.IsZero() && c.historyVerifiedAt.After(joined.SourceTime) {
			joined.SourceTime = c.historyVerifiedAt
		}
		snapshot = &joined
	}
	return savedHistory{store, stamp, snapshot, publication, docErr, publicationErr}
}

// attachSavedHistory attaches the saved history and the last readings of the
// other computers to model. Page and one-shot reads share it, so every face
// reports the same state.
func (c *serveSnapshot) attachSavedHistory(model board.Model) (board.Model, error) {
	saved := c.readSavedHistory()
	store, publication, docErr, publicationErr := saved.store, saved.publication, saved.docErr, saved.journalErr
	if stamp := remoteUsageStamp(store); stamp != c.remoteStamp {
		remote, err := loadRemoteUsage(store)
		if err != nil {
			// The totals must not look complete; the next sync repairs the file.
			remote = []board.RemoteUsage{{Name: "other computers", Error: err.Error()}}
		}
		c.remote, c.remoteStamp = remote, stamp
	}
	model.RemoteUsage = c.remote
	historyErr := errors.Join(docErr, publicationErr)
	c.historyUnavailable = historyErr != nil
	// historyVerifiedAt anchors the shallow snapshot copy at the last
	// healthy publication read alongside a valid document, so a failed
	// document write, corrupt document read, or failed journal read keeps
	// that verified idle window instead of reverting to an hours-old
	// view.json source_time. A failed document read still marks the model
	// failed before applying publication metadata so a newer journal cannot
	// advance past historyVerifiedAt.
	model = applyHistoryView(model, saved.snapshot, docErr)
	if publication != nil {
		model = board.WithMachineHistoryPublication(model, publication.At, publication.ErrorCode)
	} else {
		model = board.WithMachineHistoryPublication(model, time.Time{}, "")
	}
	if docErr == nil && publicationErr != nil {
		model = board.WithMachineHistoryStatus(model, model.UsageState != board.UsageOff, true)
	}
	c.historyChecked = store != nil
	c.historyStamp = saved.stamp
	c.historyJournalStamp, _ = historyPublicationStamp(store)
	return model, historyErr
}

func (c *serveSnapshot) load(ctx context.Context, cfg board.FileConfig, logf func(string, ...any), stop func()) board.Model {
	at := c.now()
	bucket := at.Unix() / int64(board.ServeEvery/time.Second)
	c.mu.Lock()
	defer c.mu.Unlock()
	generation, probeErr := c.store.PublishedGeneration(ctx, &c.probe)
	ownerRevision, ownerErr := c.store.OwnerInstructionStateRevision()
	probeErr = errors.Join(probeErr, ownerErr)
	fresh := c.store.Freshness()
	followedRev := c.store.FollowedRevision()
	followedKey := followedConfigKey(cfg)
	// History uses a separate failure flag, never the plan-facts error.
	if probeErr == nil && generation == c.generation && bucket == c.bucket && reflect.DeepEqual(cfg.Board, c.cfg) && fresh == c.fresh && ownerRevision == c.ownerRevision && followedRev == c.followedRevision && followedKey == c.followedKey && c.historyMatches() {
		return c.model
	}
	state, err := c.store.ReadView(ctx)
	if err != nil {
		log.Printf("amq-board: snapshot reload: %q", err.Error())
		logf("%s", board.PublicCommandDetail("snapshot not reloaded", err))
		if errors.Is(errors.Join(err, probeErr), board.ErrProjectChanged) {
			stop()
		}
		c.generation = 0
		model := c.model
		model.GeneratedAt = at
		board.MarkStale(&model)
		model.InstructionsRead = false
		model.Instructions = nil
		model.UnrecordedRead = false
		model.Unrecorded = nil
		model.OverlayRevision = ownerOverlayRevision(ownerRevision, true)
		attachFollowed(&model, *c.store, cfg, c.retroDir)
		model.Sources = append(model.Sources, board.SourceView{Name: "board-state", Status: board.StatusDegraded, Partial: true, Detail: board.PublicCommandDetail(reloadFailedDetail, err)})
		return model
	} else if probeErr != nil {
		logSnapshotProbe(logf, probeErr)
		err = probeErr
	}
	ownerStateDegraded := probeErr != nil
	if errors.Is(probeErr, board.ErrProjectChanged) {
		stop()
	}
	evidence := board.NewEvidenceHold()
	state = state.ViewContext(ctx).HoldEvidence(evidence)
	var modelCostErr error
	if c.history != nil && cfg.Usage.Enabled {
		store, _, err := c.currentHistoryView()
		// No usage store exists before the first collection.
		if err == nil || errors.Is(err, os.ErrNotExist) {
			state = attachModelCostHistory(state, store, cfg.Usage.Config.Prices, at)
		} else {
			modelCostErr = err
			state = state.WithModelCostHistory(nil, true)
		}
	}
	model := state.ProjectFreshCached(cfg.Board, at, version, fresh, board.NewRequestMemo())
	if c.history != nil && cfg.Usage.Enabled && c.historyDocumentValid {
		// Model quality below needs the projected history report. Keep the
		// history document on the model until the public-history pass completes.
		model = board.WithMachineHistorySnapshot(model, c.historySnapshot)
	}
	publicModel := model
	var evidenceErr error
	if evidenceErr = state.FillModel(ctx, &model, true); evidenceErr != nil {
		// Serve only previously verified messages after a failed refresh. The
		// first load has none, so it serves the facts its history needs.
		if c.storedCopy {
			// ReadView verified the facts it emitted. Keep those current facts,
			// before evidence filling added any message-derived rows.
			model = publicModel
		} else if c.model.GeneratedAt.IsZero() {
			model = board.HistoryFacts(model)
		} else {
			model = c.model
			model.GeneratedAt = at
			board.MarkStale(&model)
		}
		logSnapshotEvidence(logf, evidenceErr)
		err = evidenceErr
		ownerStateDegraded = true
	}
	if c.history != nil {
		if modelCostErr != nil {
			// Exact task cost is an optional projection. Its read failure must
			// not discard a valid, independently published Usage history view.
			logf("task cost history unavailable: %v", modelCostErr)
		}
		var historyErr error
		model, historyErr = c.attachSavedHistory(model)
		c.reportHistoryProblem(logf, historyErr)
	}
	if !c.skipRetro {
		if c.retro == nil {
			c.retro = newProductionRetroScheduler(*c.store, c.retroDir, c.retroRunner)
		}
		_, _, retroErr := c.retro.Sync(ctx, at, time.Local)
		if retroErr != nil {
			log.Printf("amq-board: retro schedule: %q", retroErr.Error())
			logf("%s", board.PublicCommandDetail("Retro schedule did not run", retroErr))
		}
		// No page shows Retro, so serve logs each changed configuration warning, as sync does.
		if warning := c.retro.configWarning(); warning != c.retroWarning {
			if warning != "" {
				logf("%s", warning)
			}
			c.retroWarning = warning
		}
	}
	model.OverlayRevision = ownerOverlayRevision(ownerRevision, ownerStateDegraded)
	if ownerStateDegraded {
		model.InstructionsRead = false
		model.Instructions = nil
		model.UnrecordedRead = false
		model.Unrecorded = nil
	}
	attachFollowed(&model, *c.store, cfg, c.retroDir)
	followedRev = c.store.FollowedRevision()
	if err != nil {
		// Public facts can survive a degraded read. Owner-only rows cannot:
		// neither a retained snapshot nor a retained model may restore them.
		// A degraded answer is not a cached generation. The probe must not
		// retain its error bytes once the publication recovers; force the
		// next request to reload instead of serving the degraded page.
		c.generation = 0
		model.Sources = append(model.Sources, board.SourceView{Name: "board-state", Status: board.StatusDegraded, Partial: true, Detail: board.PublicCommandDetail(reloadFailedDetail, err)})
	} else {
		c.cfg = cfg.Board
		c.fresh, c.ownerRevision, c.followedRevision, c.followedKey = fresh, ownerRevision, followedRev, followedKey
		c.evidence = evidence
		if probeErr == nil {
			c.generation, c.bucket, c.model = generation, bucket, model
		}
	}
	return model
}

// prime retains a stored page only as the last-good fallback. A zero cached
// generation forces the first background load to rebuild from publication.
func (c *serveSnapshot) prime(model board.Model) {
	c.mu.Lock()
	c.model = model
	c.generation = 0
	c.mu.Unlock()
}
