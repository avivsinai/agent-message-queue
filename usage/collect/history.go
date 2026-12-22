package collect

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/usagehold"
	"github.com/avivsinai/agent-message-queue/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

const (
	historyOperation = "transcript-history"
	historyProvider  = "history"
	historyHome      = "transcripts"
	maxHistoryLine   = 16 << 20
)

// History configures local transcript collection inside one Request pass.
// Its wall and byte budgets are independent of facts collection.
type History struct {
	Homes    map[string][]string
	Bytes    int64
	Deadline time.Duration
}

func (h History) Enabled() bool        { return len(h.Homes) != 0 }
func (r Request) historyEnabled() bool { return r.History.Enabled() }

func logHistoryFailures(result usage.Result) {
	for _, failure := range result.Failures {
		log.Printf("usage history: %s", failure.Value.Code)
	}
}

type historyStats struct {
	files, reused, appended, rebuilt int
	bytesRead                        int64
	more, full                       bool
	errors, unknown, skipped         int
	tooLarge                         int
	unindexed                        int
}

type historyByteCounter int

func (c *historyByteCounter) Write(p []byte) (int, error) {
	*c += historyByteCounter(len(p))
	return len(p), nil
}

var errHistoryFull = errors.New("history index reached capacity")

func historyDue(req Request, attempts []usage.Attempt, store edge.HistoryPersistence, now time.Time) bool {
	last := latestAttempt(historyProvider, historyHome, attempts)
	if last.IsZero() || last.After(now) || now.Sub(last) >= req.Interval {
		return true
	}
	index, err := store.LoadIndex()
	return err != nil || index.More && !index.RetryRecovery
}

// runHistoryIfDue never takes the facts lock. Its result contains only the
// failures of this pass, which Run writes to the log outside plan facts.
func runHistoryIfDue(ctx context.Context, req Request, fx edge.Effects) (usage.Result, bool) {
	provider, ok := fx.Store.(edge.HistoryProvider)
	if !ok || fx.History == nil {
		return infraFailure(usage.FailCacheRead, errors.New("history store or decoder unavailable")), true
	}
	store, err := provider.History()
	if err != nil {
		return infraFailure(usage.FailCacheRead, errors.New("history store unavailable")), true
	}
	journal, loadErr := store.LoadJournal()
	if loadErr != nil && !errors.Is(loadErr, edge.ErrCorrupt) {
		return infraFailure(usage.FailCacheRead, errors.New("history journal unavailable")), true
	}
	if !historyDue(req, journal.Attempts, store, fx.Clock()) {
		return usage.Result{}, false
	}
	release, locked, err := store.TryLock()
	if err != nil {
		return infraFailure(usage.FailLock, errors.New("history lock unavailable")), true
	}
	if !locked {
		return usage.Result{}, true
	}
	defer release()
	journal, loadErr = store.LoadJournal()
	var problems usage.Result
	if errors.Is(loadErr, edge.ErrCorrupt) {
		if err := store.SetAsideJournal(); err != nil {
			return infraFailure(usage.FailCacheWrite, errors.New("history journal recovery failed")), true
		}
		journal = edge.Journal{}
		problems = infraFailure(usage.FailJournalRecovered, errors.New("history journal recovered"))
	} else if loadErr != nil {
		return infraFailure(usage.FailCacheRead, errors.New("history journal unavailable")), true
	}
	if !historyDue(req, journal.Attempts, store, fx.Clock()) {
		return usage.Result{}, false
	}
	return usage.Merge(runHistory(ctx, req, fx.Clock(), store, fx), problems), true
}

func runHistory(ctx context.Context, req Request, now time.Time, store edge.HistoryPersistence, fx edge.Effects) usage.Result {
	wall := req.History.Deadline
	if wall <= 0 {
		wall = 15 * time.Second
	}
	wallCtx, cancel := context.WithTimeout(ctx, wall)
	defer cancel()
	attempt := usage.Attempt{ID: historyOperation + ":" + strconv.FormatInt(now.UnixNano(), 10),
		Operation: historyOperation, Key: usage.Account{Provider: historyProvider, Home: historyHome},
		ReservedAt: now, DeadlineAt: deadline(now, wallCtx), Interval: req.Interval}
	journal, err := store.LoadJournal()
	if err != nil {
		return infraFailure(usage.FailJournal, errors.New("history journal unavailable"))
	}
	journal.Attempts = usagehold.Prune(append(journal.Attempts, attempt), now)
	if err := store.SaveJournal(journal); err != nil {
		return infraFailure(usage.FailReservation, errors.New("history attempt could not be reserved"))
	}
	// The pass carries the parent context for hard cancellation only; the
	// soft wall deadline is passed separately so an expiring deadline still
	// allows bounded per-line progress while a hard cancel always stops.
	stats, err := collectHistoryPass(ctx, req.History, store, fx.History, fx.Clock, deadline(now, wallCtx))
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		stats.more = true
	}
	var got usage.Result
	if errors.Is(err, edge.ErrHistoryLimit) {
		got = infraFailure(usage.FailCacheWrite, err)
	} else if err != nil {
		got = infraFailure(usage.FailCacheRead, errors.New("history pass could not finish"))
	}
	if stats.full {
		got = usage.Merge(got, infraFailure(usage.FailCacheWrite, fmt.Errorf("history index full: %d files not indexed", stats.unindexed)))
	}
	if stats.tooLarge > 0 {
		got = usage.Merge(got, infraFailure(usage.FailCacheWrite, fmt.Errorf("%d transcript records exceed the encoded-size limit", stats.tooLarge)))
	}
	if stats.errors > 0 {
		got = usage.Merge(got, infraFailure(usage.FailCacheRead, fmt.Errorf("%d transcript reads could not finish", stats.errors)))
	}
	if stats.unknown > 0 {
		got = usage.Merge(got, infraFailure(usage.FailUnsupportedVersion, fmt.Errorf("%d transcript rows have an unverified format", stats.unknown)))
	}
	if stats.skipped > 0 {
		got = usage.Merge(got, infraFailure(usage.FailMalformed, fmt.Errorf("%d transcript rows exceed the line limit", stats.skipped)))
	}
	pass := historyPassSummary(got, stats, attempt.ReservedAt, fx.Clock())
	return finishHistory(got, attempt, fx.Clock(), journal, store, pass)
}

func historyPassSummary(got usage.Result, stats historyStats, started, finished time.Time) *edge.HistoryPass {
	pass := &edge.HistoryPass{State: "complete", FilesDiscovered: stats.files, FilesRead: stats.appended + stats.rebuilt,
		FilesReused: stats.reused, BytesRead: stats.bytesRead, More: stats.more,
		UnknownVersionResponses: stats.unknown, MalformedRows: stats.skipped, ReadErrors: stats.errors, OversizeRecords: stats.tooLarge,
		StartedAt: started.UTC(), FinishedAt: finished.UTC(), ErrorCodes: []string{}}
	seen := map[string]bool{}
	failed := false
	for _, failure := range got.Failures {
		code := "collection_error"
		switch failure.Value.Code {
		case usage.FailCacheRead, usage.FailJournal, usage.FailReservation, usage.FailLock, usage.FailUnsupportedPlatform:
			code = "cache_read"
		case usage.FailCacheWrite:
			code = "cache_write"
		case usage.FailUnsupportedVersion:
			code = "unsupported_version"
		case usage.FailMalformed:
			code = "malformed"
		case usage.FailJournalRecovered:
			code = "history_recovered"
		}
		seen[code] = true
		switch code {
		case "history_recovered", "unsupported_version", "malformed":
		case "cache_read":
			failed = failed || stats.errors == 0 && !stats.more
		case "cache_write":
			failed = failed || !stats.full && stats.tooLarge == 0
		default:
			failed = true
		}
	}
	if failed {
		pass.State = "failed"
	} else if len(seen) > 0 || stats.more || stats.full {
		pass.State = "partial"
	}
	for code := range seen {
		pass.ErrorCodes = append(pass.ErrorCodes, code)
	}
	slices.Sort(pass.ErrorCodes)
	return pass
}

func finishHistory(got usage.Result, attempt usage.Attempt, now time.Time, journal edge.Journal, store edge.HistoryPersistence, pass *edge.HistoryPass) usage.Result {
	journal.History = pass
	attempt.StartedAt = usage.Some(now)
	attempt.FinishedAt = usage.Some(now)
	if len(got.Failures) > 0 {
		attempt.FailureCode = got.Failures[0].Value.Code
	}
	for i := range journal.Attempts {
		if journal.Attempts[i].ID == attempt.ID {
			journal.Attempts[i] = attempt
		}
	}
	journal.Attempts = usagehold.Prune(journal.Attempts, now)
	if err := store.SaveJournal(journal); err != nil {
		got = usage.Merge(got, infraFailure(usage.FailJournal, errors.New("history attempt could not be recorded")))
	}
	return got
}

type historyPass struct {
	ctx      context.Context
	deadline time.Time
	clock    edge.Clock
	bytes    int64
	skipped  int
	// replacementOffset and replacementSize record the cursor and source size
	// that can safely replace a saved record during the current rebuild scan.
	rebuilding                         bool
	replacementOffset, replacementSize int64
	beforeWrite                        func() error
	// afterScan is a named read-to-stat fault-injection seam.
	// No production caller sets it.
	afterScan func() error
}

// softExpired reports whether the soft wall deadline has passed, ignoring
// context cancellation so a hard cancel stays distinguishable.
func (p *historyPass) softExpired() bool {
	return !p.deadline.IsZero() && !p.clock().Before(p.deadline)
}

func (p *historyPass) expired() bool {
	return p.ctx.Err() != nil || !p.deadline.IsZero() && !p.clock().Before(p.deadline)
}

func (p *historyPass) spent() bool {
	if p.rebuilding {
		return p.ctx.Err() != nil
	}
	return p.expired() || p.bytes <= 0
}

type historyFold struct {
	record  edge.HistoryRecord
	strings map[string]uint32
	rows    map[uint64]int
	unknown int
}

func newHistoryFold(path string, file edge.HistoryFile, previous *edge.HistoryRecord) *historyFold {
	f := &historyFold{strings: map[string]uint32{}, rows: map[uint64]int{}}
	if previous != nil {
		f.record = *previous
		f.record.Strings = slices.Clone(previous.Strings)
		f.record.Rows = slices.Clone(previous.Rows)
	} else {
		f.record = edge.HistoryRecord{Path: path, Fingerprint: file.Fingerprint, File: file}
	}
	f.record.File, f.record.Fingerprint, f.record.File.Missing = file, file.Fingerprint, false
	for i, value := range f.record.Strings {
		f.strings[value] = uint32(i)
	}
	for i, row := range f.record.Rows {
		f.rows[row.Hash] = i
	}
	return f
}

func (f *historyFold) ref(value string) uint32 {
	if i, ok := f.strings[value]; ok {
		return i
	}
	i := uint32(len(f.record.Strings))
	f.record.Strings = append(f.record.Strings, value)
	f.strings[value] = i
	return i
}

func historyHash(parts ...string) uint64 {
	h := sha256.New()
	for _, part := range parts {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(part)))
		_, _ = h.Write(size[:])
		_, _ = h.Write([]byte(part))
	}
	return binary.BigEndian.Uint64(h.Sum(nil)[:8])
}

func (f *historyFold) add(hash uint64, line edge.HistoryLine, session, cwd string, lineOffset int64, subagent bool, unknown bool) {
	if line.At.IsZero() {
		return
	}
	counts := line.Counts
	costKind := uint8(0)
	switch counts.CostKind {
	case "catalog estimate":
		costKind = 1
	case "provider-billed":
		costKind = 2
	}
	row := edge.HistoryRow{Hash: hash, At: line.At.UnixNano(), Line: lineOffset, Subagent: subagent,
		Refs: [3]uint32{f.ref(session), f.ref(cwd), f.ref(line.Model)}, Prompt: counts.In + counts.CacheRead + counts.CacheWrite,
		Counts: [5]int64{counts.In, counts.Out, counts.CacheRead, counts.CacheWrite - counts.CacheWrite1h, counts.CacheWrite1h}, CostKind: costKind,
		UnknownVersion: unknown}
	if counts.Cost != nil {
		cost := *counts.Cost
		row.Cost = &cost
	}
	if i, ok := f.rows[hash]; ok {
		if line.At.UnixNano() < f.record.Rows[i].At {
			return
		}
		f.record.Rows[i] = row
		return
	}
	if unknown {
		f.record.UnknownVersion++
		f.unknown++
	}
	f.rows[hash] = len(f.record.Rows)
	f.record.Rows = append(f.record.Rows, row)
}

func (f *historyFold) finish() {
	slices.SortFunc(f.record.Rows, func(a, b edge.HistoryRow) int {
		if a.Hash < b.Hash {
			return -1
		}
		if a.Hash > b.Hash {
			return 1
		}
		return 0
	})
}

type historyFileHeader struct {
	cwd, session, parent string
	hash                 string
	verified             bool
}

func collectHistoryPass(ctx context.Context, config History, store edge.HistoryPersistence, decoder edge.HistoryDecoder, clock edge.Clock, wallDeadline time.Time) (historyStats, error) {
	byteBudget := config.Bytes
	if byteBudget <= 0 {
		byteBudget = 512 << 20
	}
	pass := &historyPass{ctx: ctx, bytes: byteBudget, clock: clock, deadline: wallDeadline}
	stats := historyStats{}
	index, err := store.LoadIndex()
	if errors.Is(err, edge.ErrHistoryPending) {
		err = nil
	}
	if err != nil {
		if !errors.Is(err, edge.ErrCorrupt) {
			return stats, err
		}
		if err := store.SetAsideIndex(); err != nil {
			return historyStats{}, err
		}
		index = edge.HistoryIndex{Files: map[string]edge.HistoryFile{}}
		index.Recovery = &edge.HistoryRecovery{}
		index.Pending = true
		if err := store.SaveIndex(index); err != nil {
			return stats, err
		}
	}
	if index.Files == nil {
		index.Files = map[string]edge.HistoryFile{}
	}
	type priorHistoryFile struct {
		file    edge.HistoryFile
		existed bool
	}
	var priorFiles map[string]priorHistoryFile
	recordPrior := func(path string) {
		if priorFiles == nil {
			priorFiles = map[string]priorHistoryFile{}
		}
		if _, saved := priorFiles[path]; saved {
			return
		}
		prev, existed := index.Files[path]
		priorFiles[path] = priorHistoryFile{file: prev, existed: existed}
	}
	buildKnown := func() map[string]edge.HistoryFile {
		known := maps.Clone(index.Files)
		for path, prev := range priorFiles {
			if prev.existed {
				known[path] = prev.file
			} else {
				delete(known, path)
			}
		}
		return known
	}
	if index.Full {
		stats.full, stats.unindexed = index.Full, index.UnindexedFiles
	}
	if index.Pending && index.Recovery == nil {
		index.Recovery = &edge.HistoryRecovery{}
	}
	var files []historyPath
	var listingErrors int
	saveIndex := func() error {
		fitFull := func(dirty bool, cause error) error {
			var fullErr error
			stats, fullErr = finishHistoryFull(&index, buildKnown(), config, store, decoder, pass, files, dirty, stats)
			if fullErr != nil {
				if cause != nil {
					return errors.Join(cause, fullErr)
				}
				return fullErr
			}
			return errHistoryFull
		}
		var encodedLen historyByteCounter
		if err := edge.WriteHistoryIndex(&encodedLen, index); err != nil {
			return err
		}
		if int(encodedLen) > historyHighWater {
			return fitFull(true, nil)
		}
		err = store.SaveIndex(index)
		if !errors.Is(err, edge.ErrHistoryLimit) {
			return err
		}
		return fitFull(false, err)
	}
	if index.Recovery != nil && !index.Full {
		if index.Recovery.Retry {
			index.Recovery.After, index.Recovery.Retry = "", false
		}
		before := pass.bytes
		records, after, retry, readErrs, deferred, recoveryErr := store.RecoverRecords(ctx, index.Recovery.After, &pass.bytes, nil)
		stats.bytesRead += before - pass.bytes
		stats.errors += readErrs
		if readErrs > 0 {
			stats.more, index.More = true, true
			if !retry {
				// Publish the readable index without this file, but keep a later
				// resumable repair pass rather than rereading it in a tight loop.
				index.RetryRecovery, stats.more, index.More = true, true, true
			}
		}
		if deferred > 0 {
			stats.more, index.More = true, true
			index.RetryRecovery = true
		}
		index.Recovery.Retry = index.Recovery.Retry || retry
		for path, file := range records {
			recordPrior(path)
			index.Files[path] = file
		}
		if recoveryErr == nil && after == "" && !retry {
			index.Recovery, index.Pending = nil, false
			index.Revision++
			if err := saveIndex(); err != nil {
				if errors.Is(err, errHistoryFull) {
					return stats, nil
				}
				return stats, err
			}
		} else {
			retryPass := recoveryErr == nil && after == "" && index.Recovery.Retry
			if retryPass {
				index.Recovery.After, index.Recovery.Retry = "", false
			}
			if len(records) > 0 || after != index.Recovery.After || retry || retryPass {
				index.Recovery.After = after
				index.Pending, index.More = true, true
				if err := saveIndex(); err != nil {
					if errors.Is(err, errHistoryFull) {
						return stats, nil
					}
					return stats, err
				}
			}
			if recoveryErr == nil || errors.Is(recoveryErr, context.Canceled) || errors.Is(recoveryErr, context.DeadlineExceeded) {
				return stats, nil
			}
			return stats, recoveryErr
		}
	}
	priorMore := index.More
	files, listingErrors = historyPaths(config, pass, decoder)
	stats.files = len(files)
	stats.errors += listingErrors
	seen := map[string]bool{}
	for _, file := range files {
		seen[file.path] = true
	}
	indexChanged := false
	workRemains := false
	for path, file := range index.Files {
		if index.Full {
			continue
		}
		if seen[path] {
			continue
		}
		if pass.spent() {
			stats.more = true
			break
		}
		if file.Missing && file.RecordSize > 0 {
			size, mtime, statErr := store.StatRecord(path)
			switch {
			case statErr == nil && size == file.RecordSize && mtime == file.RecordMtimeNS:
				continue
			case statErr != nil && !errors.Is(statErr, fs.ErrNotExist) && !errors.Is(statErr, edge.ErrCorrupt):
				stats.errors++
				continue
			}
		}
		_, found, err := loadHistoryRecord(store, path, pass)
		if errors.Is(err, edge.ErrCorrupt) {
			if err := store.SetAsideRecord(path); err != nil {
				return stats, err
			}
			recordPrior(path)
			delete(index.Files, path)
			index.Revision++
			indexChanged = true
			continue
		}
		if err != nil {
			stats.errors++
			continue
		}
		if !found {
			recordPrior(path)
			delete(index.Files, path)
			index.Revision++
			indexChanged = true
			continue
		}
		if err := recordFileVersion(store, path, &file); err != nil {
			stats.errors++
			continue
		}
		if !file.Missing {
			file.Missing = true
		}
		recordPrior(path)
		index.Files[path] = file
		indexChanged = true
	}

	pass.beforeWrite = func() error {
		if index.Pending {
			return nil
		}
		index.Pending = true
		if err := saveIndex(); err != nil && !errors.Is(err, errHistoryFull) {
			return err
		}
		return nil
	}
	for index.RetryRecovery && !index.Full && !pass.spent() {
		before := pass.bytes
		recovered, remaining, readErrs, deferred, retryErr := store.RecoverUnreadableRecords(ctx, &pass.bytes, index.Files)
		stats.bytesRead += before - pass.bytes
		stats.errors += readErrs
		if remaining || deferred > 0 || retryErr != nil {
			stats.more = true
		}
		index.RetryRecovery = remaining || deferred > 0
		for path, file := range recovered {
			recordPrior(path)
			index.Files[path] = file
			index.Revision++
			indexChanged = true
		}
		if indexChanged {
			if err := saveIndex(); err != nil {
				if errors.Is(err, errHistoryFull) {
					return stats, nil
				}
				return stats, err
			}
			indexChanged = false
		}
		if retryErr != nil {
			if errors.Is(retryErr, context.Canceled) || errors.Is(retryErr, context.DeadlineExceeded) {
				return stats, nil
			}
			return stats, retryErr
		}
		if len(recovered) == 0 || deferred > 0 || readErrs > 0 {
			break
		}
	}
	rebuildStarted := false
	rebuilds := make([]bool, len(files))
	for i, file := range files {
		rebuilds[i] = historyFileNeedsRebuild(index.Files[file.path], decoder.Fingerprint(file.harness))
		workRemains = workRemains || rebuilds[i]
	}
	for round := 0; round < 2; round++ {
		for i, file := range files {
			if _, indexed := index.Files[file.path]; index.Full && !indexed {
				continue
			}
			if current := index.Files[file.path]; current.Missing {
				current.Missing = false
				recordPrior(file.path)
				index.Files[file.path] = current
				indexChanged = true
			}
			current := index.Files[file.path]
			fingerprint := decoder.Fingerprint(file.harness)
			settled := historyFileSettled(file.path, current, fingerprint)
			rebuild := rebuilds[i]
			if rebuild {
				if info, statErr := os.Stat(file.path); statErr != nil || !historySourceCursorUnchanged(current, info.Size(), info.ModTime().UnixNano()) {
					rebuild = false
				}
			}
			if (round == 0) == rebuild {
				if round == 0 && rebuild {
					workRemains = true
				}
				continue
			}
			if rebuild {
				workRemains = true
				if rebuildStarted {
					continue
				}
			}
			// Skip settled files directly under a spent budget so guaranteed
			// per-line progress reaches files with real work. The first saved-record
			// replacement is the exception: it must reach its old cursor before any
			// partial result may be saved.
			if pass.spent() && settled {
				if rebuild && !rebuildStarted {
					rebuildStarted = true
				} else {
					continue
				}
			}
			if !settled {
				workRemains = true
			}
			before, beforeSkipped := pass.bytes, pass.skipped
			mode, updated, err := collectHistoryFile(file, current, store, pass, decoder, !rebuild)
			pass.rebuilding = false
			stats.bytesRead += before - pass.bytes
			if err != nil {
				if errors.Is(err, errHistoryFull) {
					return stats, nil
				}
				accountHistoryReadError(&stats, err)
				continue
			}
			if updated == nil && (rebuild || mode == 2) {
				stats.more = true
			}
			switch mode {
			case 1:
				stats.appended++
			case 2:
				stats.rebuilt++
			default:
				stats.reused++
			}
			if updated != nil {
				recordPrior(file.path)
				index.Files[file.path] = *updated.record
				index.Revision++
				indexChanged = true
				stats.unknown += updated.unknown
				stats.skipped += updated.skipped - beforeSkipped
			}
		}
	}
	// More is owed only when real work remains: a spent budget with every
	// transcript settled means the scan has converged and More must settle.
	if pass.spent() && workRemains {
		stats.more = true
	}
	index.More = stats.more
	writeIndex := indexChanged || index.Pending || index.More != priorMore
	index.Pending = false
	if index.Full {
		stats, err = finishHistoryFull(&index, buildKnown(), config, store, decoder, pass, files, indexChanged, stats)
		return stats, err
	}
	if writeIndex {
		if err := saveIndex(); err != nil {
			if errors.Is(err, errHistoryFull) {
				return stats, nil
			}
			return stats, err
		}
	}
	return stats, nil
}

func accountHistoryReadError(stats *historyStats, err error) {
	switch {
	case err == nil, errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
	case errors.Is(err, edge.ErrHistoryLimit):
		stats.tooLarge++
	default:
		stats.errors++
	}
}

// finishHistoryFull publishes a readable capacity-limited prefix. Known
// indexed paths remain eligible for appends. Omitted paths are counted from
// filenames and transcript metadata, never by re-reading record bodies.
func finishHistoryFull(index *edge.HistoryIndex, known map[string]edge.HistoryFile, config History, store edge.HistoryPersistence, decoder edge.HistoryDecoder, pass *historyPass, files []historyPath, dirty bool, stats historyStats) (historyStats, error) {
	if index.Files == nil {
		index.Files = map[string]edge.HistoryFile{}
	}
	unindexed := index.UnindexedFiles
	nativeUnindexed := 0
	retryRecovery := index.RetryRecovery
	listingErrors := 0
	if files == nil {
		files, listingErrors = historyPaths(config, pass, decoder)
		stats.files = len(files)
		stats.errors += listingErrors
	}
	for _, file := range files {
		if pass.expired() {
			stats.more = true
			break
		}
		if _, ok := index.Files[file.path]; ok {
			continue
		}
		_, _, statErr := store.StatRecord(file.path)
		switch {
		case statErr == nil, errors.Is(statErr, edge.ErrCorrupt):
		case errors.Is(statErr, fs.ErrNotExist):
			nativeUnindexed++
		default:
			stats.errors++
		}
	}
	stats.more = stats.more || pass.expired()
	if !pass.expired() {
		count, err := store.CountUnindexedRecords(pass.ctx, index.Files)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				stats.more = true
			} else {
				return stats, err
			}
		} else {
			unindexed = count + nativeUnindexed
		}
	}
	changed := dirty || !index.Full || index.Pending || index.Recovery != nil || retryRecovery || index.UnindexedFiles != unindexed || index.More != stats.more
	index.Full, index.UnindexedFiles = true, unindexed
	index.Pending, index.Recovery, index.RetryRecovery, index.More = false, nil, false, stats.more
	stats.full, stats.unindexed = true, unindexed
	if !changed {
		return stats, nil
	}
	// Fit once, then account for every omitted path without another folder walk.
	before := len(index.Files)
	fitted, err := fitHistoryIndex(pass.ctx, *index, known)
	if err != nil {
		return stats, err
	}
	omitted := before - len(fitted.Files)
	*index = fitted
	index.UnindexedFiles = unindexed + omitted
	stats.unindexed = index.UnindexedFiles
	index.Revision++
	if err := store.SaveIndex(*index); err != nil {
		return stats, err
	}
	return stats, nil
}

func loadHistoryRecord(store edge.HistoryPersistence, path string, pass *historyPass) (edge.HistoryRecord, bool, error) {
	size, _, err := store.StatRecord(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return store.LoadRecord(path)
		}
		return edge.HistoryRecord{}, false, err
	}
	pass.bytes -= size
	return store.LoadRecord(path)
}

func recordFileVersion(store edge.HistoryPersistence, path string, file *edge.HistoryFile) error {
	size, mtime, err := store.StatRecord(path)
	if err != nil {
		return err
	}
	file.RecordSize, file.RecordMtimeNS = size, mtime
	return nil
}

type historyPath struct{ path, harness string }

func historyPaths(config History, pass *historyPass, decoder edge.HistoryDecoder) ([]historyPath, int) {
	seen := map[string]bool{}
	var out []historyPath
	failures := 0
	for _, harness := range []string{"claude", "pi"} {
		for _, home := range config.Homes[harness] {
			// Discovery gets its own bounded minimum budget even when the
			// scan wall deadline has expired. Sharing the expired deadline
			// made every pass stop during listing, save More, and re-run the
			// same incomplete scan without ever indexing a file. A bounded
			// listing budget lets each pass index a prefix and converge.
			budget := pass.deadline.Sub(pass.clock())
			if budget < historyDiscoveryBudget {
				budget = historyDiscoveryBudget
			}
			paths, incomplete := decoder.Paths(harness, home, budget)
			if incomplete {
				failures++
			}
			for _, path := range paths {
				if !seen[path] {
					seen[path] = true
					out = append(out, historyPath{path: path, harness: harness})
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b historyPath) int { return strings.Compare(a.path, b.path) })
	return out, failures
}

// historyDiscoveryBudget bounds each discovery listing independently of the
// scan wall deadline, so an expired scan cannot livelock on re-listing.
const historyDiscoveryBudget = 2 * time.Second

// historyCursorUnchanged is the shared unchanged-cursor predicate: a valid
// cursor with matching fingerprint, source size and mtime equal to the
// cached values, and the cursor at a complete-line boundary — either the
// offset consumed the whole file or the file was drained to EOF (which
// retains a trailing unterminated fragment until it completes). Both
// collectHistoryFile and the settled-file skip use it so they agree on
// what "unchanged" means.
func historyCursorUnchanged(current edge.HistoryFile, fingerprint string, size, mtimeNS int64) bool {
	return current.Fingerprint == fingerprint && historySourceCursorUnchanged(current, size, mtimeNS)
}

func historySourceCursorUnchanged(current edge.HistoryFile, size, mtimeNS int64) bool {
	old := current.Cursor
	return !old.Invalid() && old.Size == size && old.MtimeNS == mtimeNS &&
		(old.Offset == old.Size || current.AtEOF)
}

// historyFileSettled reports whether a transcript is provably unchanged, so
// a spent budget can skip it without rescanning. It applies the shared
// historyCursorUnchanged predicate against a fresh source-file stat. Any
// change — growth, truncation, fingerprint mismatch, a cursor short of a
// complete-line boundary, or a stat error — returns false so the file goes
// through the normal read/error path.
func historyFileSettled(path string, current edge.HistoryFile, fingerprint string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return historyCursorUnchanged(current, fingerprint, info.Size(), info.ModTime().UnixNano())
}

type historyFileUpdate struct {
	record           *edge.HistoryFile
	unknown, skipped int
}

func historyFileNeedsRebuild(current edge.HistoryFile, fingerprint string) bool {
	return current.Fingerprint != "" && current.Fingerprint != fingerprint && !current.Cursor.Invalid()
}

func collectHistoryFile(file historyPath, previousFile edge.HistoryFile, store edge.HistoryPersistence, pass *historyPass, decoder edge.HistoryDecoder, deferRebuild bool) (int, *historyFileUpdate, error) {
	fingerprint := decoder.Fingerprint(file.harness)
	f, _, reason := decoder.Open(file.path)
	if reason != "" {
		return 2, nil, errors.New(reason)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return 2, nil, err
	}
	old := previousFile.Cursor
	unchanged := historyCursorUnchanged(previousFile, fingerprint, info.Size(), info.ModTime().UnixNano())
	var recordSize, recordMtime int64
	if unchanged {
		size, mtime, statErr := store.StatRecord(file.path)
		if statErr == nil {
			recordSize, recordMtime = size, mtime
			if previousFile.Fingerprint == fingerprint && previousFile.RecordSize > 0 && size == previousFile.RecordSize && mtime == previousFile.RecordMtimeNS {
				return 0, nil, nil
			}
		} else if !errors.Is(statErr, fs.ErrNotExist) && !errors.Is(statErr, edge.ErrCorrupt) {
			return 2, nil, statErr
		}
	}
	var previous *edge.HistoryRecord
	if !old.Invalid() {
		record, found, loadErr := loadHistoryRecord(store, file.path, pass)
		switch {
		case errors.Is(loadErr, edge.ErrCorrupt):
			if asideErr := store.SetAsideRecord(file.path); asideErr != nil {
				return 2, nil, asideErr
			}
			previousFile = edge.HistoryFile{}
		case loadErr != nil:
			return 2, nil, loadErr
		case found:
			if record.File.Cursor.LastLine > 0 && record.File.Cursor.Boundary != "" {
				previous = &record
			}
		default:
			previousFile = edge.HistoryFile{}
		}
	}
	if unchanged && previous != nil && previous.Fingerprint == fingerprint {
		if recordSize == 0 {
			size, mtime, statErr := store.StatRecord(file.path)
			if statErr != nil {
				return 2, nil, statErr
			}
			recordSize, recordMtime = size, mtime
		}
		previous.File.RecordSize, previous.File.RecordMtimeNS = recordSize, recordMtime
		return 0, &historyFileUpdate{record: &previous.File}, nil
	}
	header, err := readHistoryHeader(f, file.harness, pass, decoder)
	if err != nil {
		return 2, nil, err
	}
	offset := int64(0)
	mode := 2
	if previous != nil && old.Offset > 0 && (info.Size() > old.Size || previousFile.Fingerprint == fingerprint && info.Size() >= old.Size) && old.HeaderHash == header.hash {
		if boundary, ok := historyLineHash(f, old.Offset, old.LastLine); ok && boundary == old.Boundary {
			offset, mode = old.Offset, 1
		} else {
			previous = nil
		}
	}
	if info.Size() < old.Size && previousFile.Fingerprint == fingerprint {
		previous = nil
	}
	rebuild := offset == 0 && previous != nil && previousFile.Fingerprint != "" && !previousFile.Cursor.Invalid()
	if rebuild {
		// Header and boundary changes are visible only after opening the
		// transcript. Defer them when this pass cannot finish a replacement;
		// the first rebuild of a pass is allowed to finish past soft budgets.
		// A grown, truncated, or partially read source has work that must
		// progress before a full replacement. Only settled files may defer.
		sourceSettled := false
		if currentInfo, statErr := os.Stat(file.path); statErr == nil {
			sourceSettled = historySourceCursorUnchanged(previousFile, currentInfo.Size(), currentInfo.ModTime().UnixNano())
		}
		if deferRebuild && sourceSettled {
			return mode, nil, nil
		}
		pass.rebuilding = true
		pass.replacementOffset, pass.replacementSize = old.Offset, info.Size()
	}
	fileState := previousFile
	fileState.Harness, fileState.Session, fileState.Cwd, fileState.Parent, fileState.Fingerprint = file.harness, header.session, header.cwd, header.parent, fingerprint
	fileState.Cursor.HeaderHash = header.hash
	fileState.Verified = header.verified
	fold := newHistoryFold(file.path, fileState, previous)
	end, err := historyScan(pass, f, offset, []byte(`"usage"`), func(raw []byte, lineOffset int64) {
		if header.hash == "" {
			return
		}
		switch file.harness {
		case "claude":
			line, ok := decoder.DecodeClaude(raw)
			if !ok {
				return
			}
			session, subagent := line.Session, false
			if dir := filepath.Dir(file.path); filepath.Base(dir) == "subagents" {
				session, subagent = filepath.Base(filepath.Dir(dir)), true
			}
			request := line.Request
			if request == "" {
				request = line.Session
			}
			fold.add(historyHash("claude", line.ID, request), line, session, header.cwd, lineOffset, subagent, line.UnknownVersion)
		case "pi":
			line, _, ok := decoder.DecodePi(raw, "")
			if !ok {
				return
			}
			hash := historyHash("pi-idless", file.path, strconv.FormatInt(lineOffset, 10))
			if line.ID != "" {
				hash = historyHash("pi", line.ID, strconv.FormatInt(line.At.UnixNano(), 10))
			}
			fold.add(hash, line, header.session, header.cwd, lineOffset, false, line.UnknownVersion || !header.verified)
		}
	})
	if err != nil {
		return mode, nil, err
	}
	if pass.afterScan != nil {
		if err := pass.afterScan(); err != nil {
			return mode, nil, err
		}
	}
	latest, err := f.Stat()
	if err != nil {
		return mode, nil, err
	}
	if previous != nil && previousFile.Fingerprint == fingerprint && end.offset == old.Offset && end.drained {
		// A partial append changes no rows. Keep the last complete-line
		// boundary, but remember the touched size and mtime so the next
		// pass can use the stat fast path. A budget stop is not drained.
		previous.File.Cursor.Size = end.offset + end.tail
		previous.File.Cursor.MtimeNS = info.ModTime().UnixNano()
		previous.File.AtEOF = true
		if err := recordFileVersion(store, file.path, &previous.File); err != nil {
			return 0, nil, err
		}
		return 0, &historyFileUpdate{record: &previous.File}, nil
	}
	if end.offset+end.tail > latest.Size() {
		return mode, nil, errors.New("transcript changed during read")
	}
	fold.record.File.Cursor.Size = end.offset + end.tail
	fold.record.File.Cursor.MtimeNS = info.ModTime().UnixNano()
	// The cursor is at EOF when it consumed the whole transcript, even if
	// the scan loop stopped on the soft deadline before reading the EOF
	// marker. Without this a deadline-stopped pass would never settle AtEOF
	// and backlogRemains would keep the file resumable forever.
	fold.record.File.AtEOF = end.drained || end.offset+end.tail >= latest.Size()
	if rebuild && end.offset < old.Offset && !fold.record.File.AtEOF {
		// A partial re-read never replaces a complete saved record. Keep its
		// record, index entry and pending state until coverage catches up.
		return mode, nil, nil
	}
	fold.record.File.Cursor.Offset, fold.record.File.Cursor.LastLine = end.offset, end.lastLine
	fold.record.File.Cursor.Boundary = ""
	if end.lastLine > 0 {
		boundary, ok := historyLineHash(f, end.offset, end.lastLine)
		if !ok {
			return mode, nil, errors.New("cannot hash cursor boundary")
		}
		fold.record.File.Cursor.Boundary = boundary
	}
	fold.finish()
	if err := pass.beforeWrite(); err != nil {
		return mode, nil, err
	}
	if err := store.SaveRecord(fold.record); err != nil {
		return mode, nil, err
	}
	if err := recordFileVersion(store, file.path, &fold.record.File); err != nil {
		return mode, nil, err
	}
	return mode, &historyFileUpdate{record: &fold.record.File, unknown: fold.unknown, skipped: pass.skipped}, nil
}

func readHistoryHeader(f *os.File, harness string, pass *historyPass, decoder edge.HistoryDecoder) (historyFileHeader, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return historyFileHeader{}, err
	}
	r := bufio.NewReaderSize(f, 64<<10)
	for i := 0; i < 32; i++ {
		line, _, _, tooLong, err := historyReadLine(r, pass)
		if err != nil && !errors.Is(err, io.EOF) {
			return historyFileHeader{}, err
		}
		if line == nil && tooLong {
			continue
		}
		if line == nil {
			break
		}
		switch harness {
		case "claude":
			var header struct {
				Type, SessionID string
			}
			if json.Unmarshal(line, &header) != nil || header.Type == "queue-operation" || header.Type == "summary" || header.SessionID == "" {
				continue
			}
			if cwd, ok := decoder.ClaudeCwd(line); ok {
				return historyFileHeader{cwd: cwd, session: header.SessionID, hash: historyStringHash(line), verified: true}, nil
			}
		case "pi":
			if session, ok := decoder.DecodePiSession(line); ok {
				return historyFileHeader{cwd: session.Cwd, session: session.ID, parent: session.Parent, hash: historyStringHash(line), verified: session.Verified}, nil
			}
		}
	}
	// A summary-only or headerless file is a durable empty record. Its full
	// scan advances the cursor without reading unrelated content as usage.
	return historyFileHeader{}, nil
}

func historyStringHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func historyLineHash(f *os.File, end, length int64) (string, bool) {
	if length <= 0 || length > end {
		return "", false
	}
	h := sha256.New()
	n, err := io.Copy(h, io.NewSectionReader(f, end-length, length))
	if err != nil || n != length {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

type historyScanEnd struct {
	offset, lastLine int64
	tail             int64 // unterminated bytes consumed at EOF
	drained          bool
}

func historyScan(pass *historyPass, f *os.File, offset int64, key []byte, fn func([]byte, int64)) (historyScanEnd, error) {
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return historyScanEnd{}, err
	}
	r := bufio.NewReaderSize(f, 1<<20)
	end := historyScanEnd{offset: offset}
	// The byte budget can be consumed by required record/header reads.
	// Still advance one source line, or a tiny append budget cannot progress.
	first := true
	for first || !pass.spent() {
		line, n, complete, tooLong, err := historyReadLine(r, pass)
		if err != nil && !errors.Is(err, io.EOF) {
			// A soft wall-deadline stop after at least one complete line is a
			// partial read, not a failure: return the advanced cursor so the
			// next pass resumes. Only a stop before any complete line (or a
			// hard error) propagates.
			if errors.Is(err, context.DeadlineExceeded) && end.lastLine > 0 {
				end.drained = false
				return end, nil
			}
			return end, err
		}
		if errors.Is(err, io.EOF) {
			end.tail = n
			end.drained = true
			return end, nil
		}
		if complete {
			end.lastLine, end.offset = n, end.offset+n
			if tooLong {
				pass.skipped++
			} else if bytes.Contains(line, key) {
				fn(line, end.offset-n)
			}
			if pass.replacementOffset > 0 && end.offset >= pass.replacementOffset && (pass.replacementSize == 0 || end.offset >= pass.replacementSize) {
				// The old record is covered. Do not extend a spent rebuild
				// through later appends merely because this file is growing.
				return end, nil
			}
		}
		if line == nil && !complete {
			end.tail = n
			end.drained = true
			return end, nil
		}
		first = false
	}
	return end, nil
}

// historyReadLine never retains an oversized line. It discards through the
// next newline so the file cursor can advance and later rows can be read.
func historyReadLine(r *bufio.Reader, pass *historyPass) (line []byte, n int64, complete, tooLong bool, err error) {
	var out []byte
	// The first line must advance even after the soft wall deadline: the
	// scan guarantees one line of progress per file so repeated passes
	// converge instead of re-running an empty scan forever. Context
	// cancellation is unconditional and checked separately, including on
	// the first chunk, so a canceled pass stops without consuming input.
	first := true
	for {
		// The pass context carries hard cancellation only (the soft wall
		// deadline is separate), so a canceled context always stops before
		// consuming input, even when the soft deadline has also expired.
		if err := pass.ctx.Err(); err != nil {
			return nil, n, false, tooLong, err
		}
		if pass.softExpired() && !first {
			return nil, n, false, tooLong, context.DeadlineExceeded
		}
		first = false
		chunk, readErr := r.ReadSlice('\n')
		pass.bytes -= int64(len(chunk))
		n += int64(len(chunk))
		if !tooLong {
			if len(out)+len(chunk) > maxHistoryLine {
				out = nil
				tooLong = true
			} else {
				out = append(out, chunk...)
			}
		}
		switch {
		case readErr == nil:
			if tooLong {
				return nil, n, true, true, nil
			}
			return trimHistoryLine(out), n, true, false, nil
		case errors.Is(readErr, bufio.ErrBufferFull):
			continue
		case errors.Is(readErr, io.EOF):
			return nil, n, false, tooLong, io.EOF
		default:
			return nil, n, false, tooLong, readErr
		}
	}
}

func trimHistoryLine(line []byte) []byte {
	for len(line) > 0 && (line[len(line)-1] == '\n' || line[len(line)-1] == '\r') {
		line = line[:len(line)-1]
	}
	return line
}
