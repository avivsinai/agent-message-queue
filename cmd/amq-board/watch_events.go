package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/cmd/amq-board/internal/dirwatch"
	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	watchDebounce      = 5 * time.Second
	watchEventGap      = time.Minute
	watchSlowPass      = boardusage.HistoryPublishInterval
	watchFloorGap      = time.Minute
	watchRetryGap      = time.Minute
	refreshRequestDir  = "refresh-requests"
	watchMemoryRelease = 5 * time.Minute
)

type watchDirectories struct {
	MembershipIncomplete bool
	Paths                []string
	Agents               map[string]bool
	Mailboxes            map[string]bool
	OwnerInboxes         map[string]bool
	Requests             string
}

// WatchDirectories returns only canonical queue directories already named
// by the publication and the pinned route. It never scans arbitrary roots.
func WatchDirectories(state board.Snapshot, root boardContext, current string) (watchDirectories, error) {
	answer := watchDirectories{Agents: map[string]bool{}, Mailboxes: map[string]bool{}, OwnerInboxes: map[string]bool{}, Requests: filepath.Join(current, refreshRequestDir)}
	if state.BaseRoot == "" || root.BaseRoot != state.BaseRoot {
		return answer, errors.New("watch roots do not match the pinned publication")
	}
	canonical, err := filepath.EvalSymlinks(state.BaseRoot)
	if err != nil {
		return answer, fmt.Errorf("watch base root: %w", err)
	}
	if canonical != root.BaseRoot && canonical != root.Root {
		return answer, errors.New("watch base root is not canonical")
	}
	addExact := func(path string) {
		if !slices.Contains(answer.Paths, path) {
			answer.Paths = append(answer.Paths, path)
		}
	}
	addExisting := func(path string) error {
		for {
			info, err := os.Lstat(path)
			if err == nil {
				if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
					return fmt.Errorf("watch path is not a real directory: %s", path)
				}
				addExact(path)
				return nil
			}
			if !os.IsNotExist(err) {
				return fmt.Errorf("inspect watch path %s: %w", path, err)
			}
			parent := filepath.Dir(path)
			if parent == path {
				return fmt.Errorf("no existing watch parent: %s", path)
			}
			path = parent
		}
	}
	addRoot := func(path, session string) error {
		path = filepath.Clean(path)
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("watch root %s: %w", session, err)
		}
		if resolved != path {
			return fmt.Errorf("watch root %s is not canonical", session)
		}
		rel, err := filepath.Rel(canonical, resolved)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("watch root %s is outside the publication base", session)
		}
		answer.Agents[resolved] = true
		if err := addExisting(fsq.AgentsRoot(resolved)); err != nil {
			return err
		}
		return nil
	}
	if err := addRoot(state.BaseRoot, ""); err != nil {
		return answer, err
	}
	// Session membership is a child of the base queue. Watching the parent
	// discovers a newly named session before its first mail arrives.
	addExact(canonical)

	for _, result := range state.Input.Results {
		if result.Name != "amq" {
			continue
		}
		if !result.Result.ReadFailed && result.Result.AMQ != nil {
			// The base queue may be an explicit member alongside named sessions.
			for _, session := range result.Result.AMQ.Sessions {
				if session.Name == "" && filepath.Clean(session.Path) == state.BaseRoot {
					continue
				}
				if fsq.ValidateHandle(session.Name) != nil {
					return answer, errors.New("publication has an invalid watch session")
				}
				expected := filepath.Join(state.BaseRoot, session.Name)
				if filepath.Clean(session.Path) != expected {
					return answer, fmt.Errorf("watch session %s has a non-canonical path", session.Name)
				}
				if err := addRoot(expected, session.Name); err != nil {
					return answer, err
				}
			}
		}
		for _, seat := range result.Result.Roster {
			if !seat.ValidHandle || fsq.ValidateHandle(seat.Handle) != nil {
				return answer, errors.New("publication has an invalid mailbox handle")
			}
			sessionRoot := state.BaseRoot
			if seat.Session != "" {
				if fsq.ValidateHandle(seat.Session) != nil {
					return answer, errors.New("publication has an invalid roster session")
				}
				sessionRoot = filepath.Join(state.BaseRoot, seat.Session)
				if result.Result.AMQ == nil {
					return answer, errors.New("roster names a session without AMQ context")
				}
			}
			if !answer.Agents[filepath.Clean(sessionRoot)] {
				// A valid named roster session missing from a completed session
				// list is unknown membership. rebuild requires a validated watch
				// with the same root identity before it retains the old directory set.
				if result.Result.AMQ != nil && seat.Session != "" {
					answer.MembershipIncomplete = true
					continue
				}
				return answer, errors.New("publication has a mailbox outside a watched AMQ session")
			}
			mailbox := fsq.AgentBase(sessionRoot, seat.Handle)
			answer.Mailboxes[mailbox] = true
			if seat.Handle == thread.HumanHandle {
				answer.OwnerInboxes[fsq.AgentInboxNew(sessionRoot, seat.Handle)] = true
				answer.OwnerInboxes[fsq.AgentInboxCur(sessionRoot, seat.Handle)] = true
			}
			// Presence and a prompt marker are direct children of the mailbox.
			// Directory watches do not observe those files from their parent.
			if err := addExisting(mailbox); err != nil {
				return answer, err
			}
			for _, dir := range []string{
				fsq.AgentInboxNew(sessionRoot, seat.Handle),
				fsq.AgentInboxCur(sessionRoot, seat.Handle),
				fsq.AgentOutboxSent(sessionRoot, seat.Handle),
				fsq.AgentReceipts(sessionRoot, seat.Handle),
			} {
				if err := addExisting(dir); err != nil {
					return answer, err
				}
			}
			// A prompt marker can be one file or a directory. Its agents
			// parent observes either creation; a directory also watches entries.
			if info, err := os.Lstat(filepath.Join(mailbox, ".wake.dialog")); err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
				addExact(filepath.Join(mailbox, ".wake.dialog"))
			}
		}
	}
	addExact(answer.Requests)
	return answer, nil
}

// NeedsRequest reports whether a reader's confirmed pass is beyond the
// ordinary refresh interval. A confirmation is not a new fact measurement.
func NeedsRequest(model board.Model, now time.Time) bool {
	return model.Generation != 0 && now.Sub(model.PublishedAt) >= watchRetryGap && now.Sub(model.ConfirmedAt) >= watchRetryGap
}
func requestRefresh(store *board.Store, generation uint64, now time.Time) error {
	dir := filepath.Join(store.Dir, refreshRequestDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(struct {
		Generation uint64    `json:"generation,omitempty"`
		At         time.Time `json:"at"`
	}{Generation: generation, At: now.UTC()})
	if err != nil {
		return err
	}
	_, err = fsq.WriteStateFile(filepath.Dir(dir), filepath.Base(dir)+"/refresh.json", append(data, '\n'), 0o600)
	return err
}

type directoryWatch interface {
	Events() <-chan string
	Errors() <-chan error
	Close()
}

type directoryWatchOpener func([]string) (directoryWatch, error)

type liveDirectoryWatch struct{ watcher *dirwatch.Watch }

func (w *liveDirectoryWatch) Events() <-chan string { return w.watcher.Changed() }
func (w *liveDirectoryWatch) Errors() <-chan error  { return w.watcher.Errors() }
func (w *liveDirectoryWatch) Close()                { _ = w.watcher.Close() }

func openDirectoryWatch(paths []string) (directoryWatch, error) {
	watcher, err := dirwatch.Open(paths)
	if err != nil {
		return nil, err
	}
	return &liveDirectoryWatch{watcher}, nil
}

type validatedWatchDirectories struct {
	root boardContext
	dirs watchDirectories
}

type watchTiming struct {
	lastEventPass time.Time
	debounceUntil time.Time
	pending       bool
	ownerFast     bool
}

func (t *watchTiming) changed(now time.Time, membership bool) {
	t.pending = true
	if membership {
		t.debounceUntil = now
	} else {
		t.debounceUntil = now.Add(watchDebounce)
	}
}

func (t *watchTiming) ownerChanged(now time.Time) {
	t.changed(now, false)
	t.ownerFast = true
}

func (t watchTiming) ready(now time.Time) bool {
	if !t.pending || now.Before(t.debounceUntil) {
		return false
	}
	return t.ownerFast || now.Sub(t.lastEventPass) >= watchEventGap
}

func (t watchTiming) next() time.Time {
	if !t.pending {
		return time.Time{}
	}
	at := t.debounceUntil
	if start := t.lastEventPass.Add(watchEventGap); !t.ownerFast && start.After(at) {
		at = start
	}
	return at
}

// eventScheduler performs all source reads serially. A directory event tells
// only the board to acquire: never the OS watcher to certify a fact.
type eventScheduler struct {
	run          *syncRun
	acquire      func(context.Context) (board.Snapshot, error)
	history      func(context.Context)
	floor        *floorNotifier
	popups       *questionPopup
	log          func(string, ...any)
	open         directoryWatchOpener
	root         func() (boardContext, error)
	now          func() time.Time
	timer        func(time.Duration) (<-chan time.Time, func())
	watcher      directoryWatch
	events       <-chan string
	watchErr     <-chan error
	lastCause    string
	watchPaths   []string
	validated    *validatedWatchDirectories
	mailboxFacts map[string]mailboxFacts
	timing       watchTiming
	mailboxes    map[string]bool
	ownerInboxes map[string]bool
	fallbacks    []watchFallback
	lastFallback time.Time
	nextPass     time.Time
	nextFloor    time.Time
	// refresh is non-nil only when --watch is active. At the end of each
	// pass the driver runs the cadence Check; on Ready it Arms, runs the
	// normal stop and Replaces. The returned channels let the driver
	// pick between the timer and an interruptible wait cycle, since after
	// an armed attempt os/exec replaces the running image and the
	// loop never resumes.
	refresh *boardRefreshDriver
}

type watchFallback struct {
	at    time.Time
	cause string
}

// recordFallback turns three fallbacks in one hour into one
// retained board source fact. The immediate pass publishes that fact rather
// than waiting for another fallback; a later storm updates the same source.
func (s *eventScheduler) recordFallback(now time.Time, cause string) {
	firstCurrent := 0
	for firstCurrent < len(s.fallbacks) && now.Sub(s.fallbacks[firstCurrent].at) >= time.Hour {
		firstCurrent++
	}
	s.fallbacks = append([]watchFallback(nil), s.fallbacks[firstCurrent:]...)
	s.fallbacks = append(s.fallbacks, watchFallback{at: now, cause: cause})
	s.lastFallback = now
	if len(s.fallbacks) < 3 {
		return
	}
	s.fallbacks = s.fallbacks[:0]
	detail := "repeated full passes: " + cause
	s.report("amq-board: %s\n", detail)
	s.run.setWatcherHealth(board.NamedResult{Name: "board-watcher", Result: board.Result{
		Status: board.StatusDegraded, ObservedAt: now, Detail: detail,
	}})
	s.nextPass = now
}

func (s *eventScheduler) report(format string, args ...any) {
	if s.log != nil {
		s.log(format, args...)
	}
}

func (s *eventScheduler) failCause(cause string) {
	if cause == s.lastCause {
		return
	}
	s.lastCause = cause
	s.report("amq-board: directory watch unavailable; full passes retry until it works again: %s\n", cause)
}

func causeOfWatchError(err error) string {
	if err == nil {
		return "directory error stream closed"
	}
	return err.Error()
}

func (s *eventScheduler) membership(path string) bool {
	return filepath.Clean(path) == filepath.Clean(s.run.held.BaseRoot) || filepath.Base(path) == "agents"
}

type mailboxFacts struct {
	presence    map[string]any
	markerType  os.FileMode
	markerMtime time.Time
}

// readMailboxFacts reads only the direct-child mailbox facts used by the
// board projection. LastSeen is heartbeat time, not a source fact.
func readMailboxFacts(path string) (mailboxFacts, error) {
	var facts mailboxFacts
	data, err := fsq.ReadRegularNoFollowBounded(filepath.Join(path, "presence.json"), 64<<10)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &facts.presence); err != nil {
			return mailboxFacts{}, err
		}
		delete(facts.presence, "last_seen")
	case !os.IsNotExist(err):
		return mailboxFacts{}, err
	}
	info, err := os.Lstat(filepath.Join(path, ".wake.dialog"))
	if err != nil && !os.IsNotExist(err) {
		return mailboxFacts{}, err
	}
	if err == nil {
		facts.markerType = info.Mode().Type()
		facts.markerMtime = info.ModTime()
	}
	return facts, nil
}

func (s *eventScheduler) changed(path string) {
	path = filepath.Clean(path)
	if s.ownerInboxes[path] {
		s.timing.ownerChanged(s.now())
		return
	}
	if s.mailboxes[path] {
		facts, err := readMailboxFacts(path)
		if err == nil {
			previous, hasBaseline := s.mailboxFacts[path]
			if hasBaseline && reflect.DeepEqual(facts, previous) {
				return
			}
		}
	}
	s.timing.changed(s.now(), s.membership(path))
}

func sameWatchDirectories(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for _, path := range left {
		if !slices.Contains(right, path) {
			return false
		}
	}
	return true
}

func (s *eventScheduler) closeWatch() {
	if s.watcher != nil {
		w := s.watcher
		w.Close()
		// Changes before a rebuild are still real requests. Retain one
		// follow-up even if the old watch's delivery overlapped its close.
		for path := range w.Events() {
			s.changed(path)
		}
		for err := range w.Errors() {
			if err != nil {
				s.report("amq-board: directory watch closed: %v\n", err)
			}
		}
	}
	s.watcher, s.events, s.watchErr = nil, nil, nil
	s.watchPaths, s.mailboxes, s.mailboxFacts = nil, nil, nil
	s.ownerInboxes = nil
	s.validated = nil
}

func (s *eventScheduler) readAllMailboxFacts() map[string]mailboxFacts {
	facts := make(map[string]mailboxFacts, len(s.mailboxes))
	for path := range s.mailboxes {
		if mailbox, err := readMailboxFacts(path); err == nil {
			facts[path] = mailbox
		}
	}
	return facts
}

func (s *eventScheduler) rebuilt(now time.Time) {
	if s.now == nil || s.lastFallback.IsZero() || now.Sub(s.lastFallback) < time.Hour {
		return
	}
	if s.run.clearWatcherHealth() {
		s.report("amq-board: directory watch works again\n")
	}
	// Publish removal of the retained health fact instead of leaving the last
	// degraded snapshot served until the ordinary ten-minute source pass.
	s.nextPass = now
	s.fallbacks = nil
	s.lastFallback = time.Time{}
}

func (s *eventScheduler) rebuild(state board.Snapshot) error {
	root, err := s.root()
	if err != nil {
		s.closeWatch()
		return err
	}
	// Request setup can create extension parents. Do it before collecting
	// paths so ordinary setup does not reopen the watch after the first pass
	// and disturb the baseline used for events from that pass.
	if err := os.MkdirAll(filepath.Join(s.run.store.Dir, refreshRequestDir), 0o700); err != nil {
		s.closeWatch()
		return err
	}
	if root.RootID == "" || root.BaseRootID == "" || state.BaseRootID == "" || root.BaseRootID != state.BaseRootID || root.BaseRoot != state.BaseRoot {
		s.closeWatch()
		return errors.New("watch publication and pinned root identities disagree")
	}
	if partialAMQRead(state) {
		if s.validated == nil || s.watcher == nil {
			s.closeWatch()
			return errors.New("AMQ session membership has not been validated for this root and identity")
		}
		if !sameWatchRoot(s.validated.root, root, state) {
			s.closeWatch()
			return errors.New("AMQ session membership root or identity changed during a partial read")
		}
		// A partial AMQ pass cannot validate or invalidate membership. Keep
		// only the currently open, previously validated watcher and ordinary
		// event cadence; the next complete source pass reconciles membership.
		s.mailboxes = s.validated.dirs.Mailboxes
		s.ownerInboxes = s.validated.dirs.OwnerInboxes
		return nil
	}
	dirs, err := WatchDirectories(state, root, s.run.store.Dir)
	if err != nil {
		s.closeWatch()
		return err
	}
	for _, result := range state.Input.Results {
		if result.Name == "amq" && !result.Result.ReadFailed && result.Result.AMQ != nil && result.Result.AMQ.BaseRoot != "" &&
			filepath.Clean(result.Result.AMQ.BaseRoot) != filepath.Clean(state.BaseRoot) {
			s.closeWatch()
			return errors.New("completed AMQ membership contradicts the pinned base root")
		}
	}
	if dirs.MembershipIncomplete {
		if s.validated == nil || s.watcher == nil || !sameWatchRoot(s.validated.root, root, state) {
			s.closeWatch()
			return errors.New("AMQ session membership is incomplete without a validated watch for this root and identity")
		}
		s.mailboxes = s.validated.dirs.Mailboxes
		s.ownerInboxes = s.validated.dirs.OwnerInboxes
		return nil
	}
	if s.watcher != nil && s.validated != nil && sameWatchRoot(s.validated.root, root, state) && sameWatchDirectories(s.watchPaths, dirs.Paths) && maps.Equal(s.mailboxes, dirs.Mailboxes) {
		s.lastCause = ""
		s.mailboxes = dirs.Mailboxes
		s.ownerInboxes = dirs.OwnerInboxes
		s.validated = &validatedWatchDirectories{root: root, dirs: dirs}
		return nil
	}
	s.closeWatch()
	watcher, err := s.open(dirs.Paths)
	if err != nil {
		return err
	}
	s.watcher, s.events, s.watchErr = watcher, watcher.Events(), watcher.Errors()
	s.watchPaths, s.mailboxes = dirs.Paths, dirs.Mailboxes
	s.ownerInboxes = dirs.OwnerInboxes
	s.lastCause = ""
	s.validated = &validatedWatchDirectories{root: root, dirs: dirs}
	if s.now != nil {
		s.rebuilt(s.now())
	}
	return nil
}

func partialAMQRead(state board.Snapshot) bool {
	for _, result := range state.Input.Results {
		if result.Name != "amq" {
			continue
		}
		if result.Result.ReadFailed {
			return true
		}
		if result.Result.AMQ == nil {
			return true
		}
		if result.Result.AMQ.BaseRoot == "" {
			return len(result.Result.AMQ.Sessions) == 0
		}
		if filepath.Clean(result.Result.AMQ.BaseRoot) != filepath.Clean(state.BaseRoot) {
			return false
		}
	}
	return false
}

func sameWatchRoot(validated, current boardContext, state board.Snapshot) bool {
	return current.BaseRoot == state.BaseRoot && current.Root == validated.Root && current.BaseRoot == validated.BaseRoot &&
		current.RootID != "" && current.RootID == validated.RootID && current.BaseRootID != "" && current.BaseRootID == validated.BaseRootID &&
		state.BaseRootID != "" && state.BaseRootID == current.BaseRootID
}

// reopenValidated reopens only the directory set whose root and identity
// were already validated. Overflow cannot use a partial publication to build
// a new set, but the complete acquisition immediately after this must still
// see directory changes that arrive during its source reads.
func (s *eventScheduler) reopenValidated() error {
	validated := s.validated
	if validated == nil {
		s.closeWatch()
		return errors.New("directory watch overflow has no validated membership")
	}
	root, err := s.root()
	if err != nil {
		s.closeWatch()
		return err
	}
	if !sameWatchRoot(validated.root, root, s.run.held) {
		s.closeWatch()
		return errors.New("directory watch overflow root or identity changed")
	}
	s.closeWatch()
	watcher, err := s.open(validated.dirs.Paths)
	if err != nil {
		return err
	}
	s.validated = validated
	s.watcher, s.events, s.watchErr = watcher, watcher.Events(), watcher.Errors()
	s.watchPaths, s.mailboxes = validated.dirs.Paths, validated.dirs.Mailboxes
	s.ownerInboxes = validated.dirs.OwnerInboxes
	s.lastCause = ""
	return nil
}

func (s *eventScheduler) close() { s.closeWatch() }

// Start acquires immediately. Subsequent work follows a queue change, a
// reader request, a ten-minute floor, or a watch-failure recovery.
// waitUntil includes acquisition, debounce, floor and independent refresh
// wakeups. The refresh timer must cap the ten-minute idle acquisition wait.
func (s *eventScheduler) waitUntil(now time.Time) time.Time {
	wait := s.nextPass
	if wait.IsZero() && (s.events != nil || s.watcher != nil) {
		// A live watch with no source deadline must still arm the floor timer.
		wait = now
	}
	if s.events != nil || s.watcher != nil {
		if at := s.timing.next(); !at.IsZero() && at.Before(wait) {
			wait = at
		}
	}
	if s.nextFloor.Before(wait) {
		wait = s.nextFloor
	}
	// The self-refresh clock is an independent five-minute wakeup,
	// not merely a rate limit evaluated at the ten-minute slow pass.
	if s.refresh != nil {
		if at := s.refresh.nextTimer(s.now()); at.Before(wait) {
			wait = at
		}
	}
	return wait
}

// Busy passes release at most once per interval; an idle floor pass always does.
func releaseWatchMemory(now, last time.Time, busy bool, release func()) time.Time {
	if !busy || last.IsZero() || now.Sub(last) >= watchMemoryRelease {
		release()
		return now
	}
	return last
}

func (s *eventScheduler) await(ctx context.Context) int {
	defer s.close()
	if s.now == nil {
		s.now = time.Now
	}
	s.nextPass, s.nextFloor = s.now(), s.now().Add(watchFloorGap)
	pause := func(delay time.Duration) (<-chan time.Time, func()) {
		t := time.NewTimer(delay)
		return t.C, func() { t.Stop() }
	}
	if s.timer != nil {
		pause = s.timer
	}
	if s.open == nil {
		s.open = openDirectoryWatch
	}
	if s.acquire == nil {
		s.acquire = s.run.pass
	}
	if s.root == nil {
		s.root = func() (boardContext, error) { return readBoardContext(ctx, s.run.env) }
	}
	// Arm the last known queue directories before the initial source read;
	// events during that read must survive its publication and reopen.
	if err := s.rebuild(s.run.held); err != nil {
		s.failCause(err.Error())
	}
	// A restarted service only has the prior source pass, which normally runs
	// less frequently than the floor. After the first tick use the floor cadence.
	var lastFloor time.Time
	interval := watchSlowPass
	if s.floor != nil {
		lastFloor = s.run.held.SourceObservedAt(s.run.store.Freshness())
	}
	afterFloorGap := func(now time.Time) bool {
		// Wall time includes system sleep even on clocks whose monotonic time pauses.
		return !lastFloor.IsZero() && now.UTC().Sub(lastFloor.UTC()) >= 3*interval
	}
	lastRelease := time.Time{}
	releaseMemory := func(now time.Time, busy bool) {
		lastRelease = releaseWatchMemory(now, lastRelease, busy, debug.FreeOSMemory)
	}
	var lastErr string
	for {
		now := s.now()
		afterGap := afterFloorGap(now)
		acquire := afterGap || !s.nextPass.After(now) || s.timing.ready(now)
		if !acquire && !s.nextFloor.After(now) {
			if s.floor != nil {
				s.floor.passWithReadiness(ctx, s.run.held, nil, false, !s.timing.pending && !acquire)
				lastFloor, interval = s.now(), watchFloorGap
				// No history pass follows an idle floor pass, so nothing else promptly returns its dead heap to the system.
				releaseMemory(s.now(), false)
			}
			s.nextFloor = now.Add(watchFloorGap)
		}
		if acquire {
			event := s.timing.pending
			beforePass := s.readAllMailboxFacts()
			state, err := s.acquire(ctx)
			if ctx.Err() != nil {
				return 0
			}
			switch {
			case err == nil:
				s.report("amq-board: published generation %d, %d tasks\n", state.Generation, state.CurrentTaskCount())
				lastErr = ""
			case errors.Is(err, board.ErrProjectChanged):
				s.report("%v", err)
				return exitGeneral
			default:
				if err.Error() != lastErr {
					s.report("%v", err)
					lastErr = err.Error()
				}
			}
			if s.floor != nil {
				afterGap = afterGap || afterFloorGap(s.now())
				s.floor.pass(ctx, state, err, afterGap)
				lastFloor, interval = s.now(), watchFloorGap
			}
			if s.popups != nil && s.run.loader != nil {
				s.popups.pass(ctx, state, err, s.run.loader.ReloadConfig().Board)
			}
			if event {
				s.timing.lastEventPass = now
			}
			s.timing.pending = false
			s.timing.ownerFast = false
			if err == nil {
				// Capture before source reads: an event arriving during this pass
				// compares to the old state and requests the next acquisition.
				s.mailboxFacts = beforePass
			}
			if s.history != nil && ctx.Err() == nil {
				// Publish facts first. History runs once, bounded, before the wait.
				// This synchronous history-only call can delay the next rebuild
				// by its 15-second deadline. Facts are already published.
				s.history(ctx)
			}
			releaseMemory(s.now(), true)
			s.nextPass, s.nextFloor = s.now().Add(watchSlowPass), s.now().Add(watchFloorGap)
			if afterGap {
				// Retry sources before the next floor evaluation after a gap.
				s.nextPass = s.nextFloor
			}
			if err == nil {
				if err := s.rebuild(state); err != nil {
					s.failCause(err.Error())
					s.nextPass = s.now().Add(watchRetryGap)
					s.recordFallback(s.now(), err.Error())
				} else if s.refresh != nil {
					s.refresh.settle(now)
				}
			} else {
				s.nextPass = s.now().Add(watchRetryGap)
				s.recordFallback(s.now(), err.Error())
			}
		}
		if s.refresh != nil {
			s.maybeRefresh(s.now())
		}
		wait := s.waitUntil(s.now())
		tick, stop := pause(wait.Sub(s.now()))
		select {
		case <-ctx.Done():
			stop()
			return 0
		case <-tick:
		case path, ok := <-s.events:
			stop()
			if !ok {
				s.failCause("directory event stream closed")
				s.closeWatch()
				s.nextPass = now.Add(watchRetryGap)
				s.recordFallback(s.now(), "directory event stream closed")
				continue
			}
			// A mailbox addition/removal needs no debounce: it must reopen the
			// directory set before an event in its new mailbox can be missed.
			s.changed(path)
		case err, ok := <-s.watchErr:
			stop()
			if ok && errors.Is(err, fs.ErrNotExist) {
				// A watched optional directory can disappear during normal use.
				// Reconcile its membership instead of treating removal as watch failure.
				if err := s.rebuild(s.run.held); err != nil {
					s.failCause(err.Error())
					s.nextPass = s.now().Add(watchRetryGap)
					s.recordFallback(s.now(), err.Error())
				} else {
					s.nextPass = s.now()
				}
				continue
			}
			if ok && errors.Is(err, dirwatch.ErrOverflow) {
				// Overflow loses an unknown set of events. Reopen the validated
				// directory set before reconciliation so changes during the pass
				// remain queued; the resulting publication then refreshes it.
				s.report("amq-board: directory watch overflow; running one immediate full reconciliation\n")
				if err := s.reopenValidated(); err != nil {
					s.failCause(err.Error())
					s.nextPass = s.now().Add(watchRetryGap)
					s.recordFallback(s.now(), err.Error())
				} else {
					s.nextPass = s.now()
				}
				continue
			}
			cause := "directory error stream closed"
			if ok {
				cause = causeOfWatchError(err)
			}
			s.failCause(cause)
			s.closeWatch()
			s.nextPass = s.now().Add(watchRetryGap)
			s.recordFallback(s.now(), cause)
		}
	}
}

// historyCancellationOnly ignores only cancellation itself. A joined error
// can also carry a real history recovery failure that the owner must see.
func historyCancellationOnly(err error) bool {
	if err == nil {
		return true
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		parts := joined.Unwrap()
		if len(parts) == 0 {
			return errors.Is(err, context.Canceled)
		}
		for _, part := range parts {
			if !historyCancellationOnly(part) {
				return false
			}
		}
		return true
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		cause := wrapped.Unwrap()
		if cause == nil {
			return errors.Is(err, context.Canceled)
		}
		return historyCancellationOnly(cause)
	}
	return errors.Is(err, context.Canceled)
}

func startEventScheduler(run *syncRun, floor *floorNotifier, log func(string, ...any), now func() time.Time) *eventScheduler {
	scheduler := &eventScheduler{run: run, floor: floor, log: log, now: now}
	if run != nil {
		scheduler.popups = newQuestionPopup(run, log)
	}
	if run != nil && run.limits != nil && run.loader != nil {
		scheduler.history = func(ctx context.Context) {
			if settings := run.loader.ReloadConfig().Usage; settings.Enabled {
				if err := run.limits.collectHistory(ctx, settings.Config); err != nil && !historyCancellationOnly(err) {
					scheduler.report("amq-board: history pass: %v\n", err)
				}
			}
		}
	}
	return scheduler
}
