package main

// Shared phrasing for self-refresh across the board watch and the board
// page process family; the actual checks live in package selfupgrade.
//
// Both faces build a selfupgrade.Controller from the running invocation and
// the store's directory, and run the rulings R1/R2 cadence: at a quiet
// moment Check; when ready Arm; perform the normal stop; Replace with the
// running argv/env, but the watch without its one-time --init; if Replace
// returns, keep going on the running image.
// Settle is reported after the first clean pass on the new image.
//
// The watch's safe point is between two acquisition passes and after any
// pending floor notifications, before the next timer wait. The serve's safe
// point is zero admitted HTTP handlers, with the listener descriptor (and
// only the listener descriptor) handed to the next image. Live work is not
// retried after a refresh; the normal stop semantics apply.

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

// boardSelfUpgradeInterval matches the watch's existing 30 s self-upgrade
// poll cadence (and the slice-1 contract). Every face Check never runs more
// often than this and is additionally gated by the wait's own cadence.
// boardRunFromStore is replaced by TestMain so tests never re-exec their
// own test runner when exercising route and controller behavior.
var boardRunFromStore = selfupgrade.RunFromStore

const boardSelfUpgradeInterval = 30 * time.Second

// boardSelfUpgradeTimer is the periodic cadence for both faces. A slower
// timer is re-checked only when a pass or an event happened to fire earlier
// — the controller Check is rate-limited independently above.
const boardSelfUpgradeTimer = 5 * time.Minute

// refreshController is the existing Controller contract. Production uses
// *selfupgrade.Controller; tests record at this same Check, Arm, Replace and
// Settle boundary without inventing a second hand-off path.
type refreshController interface {
	Check(time.Time) selfupgrade.Decision
	Arm(selfupgrade.ImageEvidence, time.Time) error
	Replace(time.Time, []string, []string) (returnErr error)
	Settle(time.Time) error
}

// boardRefreshDriver couples one Controller to one loop. The mutable clock
// is a named no-child test seam; production installs time.Now.
type boardRefreshDriver struct {
	ctrl    refreshController
	process string
	logf    func(string, ...any)
	now     func() time.Time

	lastCheck time.Time
	settled   bool
	lastState selfupgrade.State
	settleErr string
}

func (d *boardRefreshDriver) settle(now time.Time) {
	if d.ctrl == nil || d.settled {
		return
	}
	err := d.ctrl.Settle(now)
	if err != nil {
		if d.logf != nil && err.Error() != d.settleErr {
			d.logf("self-upgrade settle: %v", err)
		}
		d.settleErr = err.Error()
		return
	}
	d.settled = true
	d.settleErr = ""
}

func (d *boardRefreshDriver) nextTimer(now time.Time) time.Time {
	if d.lastCheck.IsZero() {
		return now
	}
	return d.lastCheck.Add(boardSelfUpgradeTimer)
}

// tick uses one clock for the 30-second rate limit and the independent timer.
func (d *boardRefreshDriver) tick(now time.Time) (selfupgrade.Decision, bool) {
	if !d.lastCheck.IsZero() && now.Sub(d.lastCheck) < boardSelfUpgradeInterval {
		return selfupgrade.Decision{}, false
	}
	d.lastCheck = now
	if d.ctrl == nil {
		return selfupgrade.Decision{}, false
	}
	dec := d.ctrl.Check(now)
	d.lastState = dec.State
	return dec, true
}

// replaceWithArmedAttempt passes the exact checked candidate through Arm and
// then runs Replace once. Every return keeps the running image alive.
func (d *boardRefreshDriver) replaceWithArmedAttempt(dec selfupgrade.Decision, argv, env []string) error {
	if err := d.arm(dec); err != nil {
		return err
	}
	return d.replace(argv, env)
}

func (d *boardRefreshDriver) arm(dec selfupgrade.Decision) error {
	if d.ctrl == nil {
		return nil
	}
	return d.ctrl.Arm(dec.Candidate, d.now())
}

func (d *boardRefreshDriver) replace(argv, env []string) error {
	if d.ctrl == nil {
		return nil
	}
	return d.ctrl.Replace(d.now(), argv, env)
}

func newServeRefreshDriver(ctrl refreshController, logf func(string, ...any)) *boardRefreshDriver {
	return &boardRefreshDriver{ctrl: ctrl, process: "serve", logf: logf, now: time.Now}
}

// newBoardWatchController builds the watch controller contracted by the
// spec. The store directory is the state directory of the watch so the
// record and attempts live beside the publish state it owns.
func newBoardWatchController(stateDir string, noSelfUpgrade bool, logf func(string, ...any)) *selfupgrade.Controller {
	return selfupgrade.NewController(selfupgrade.Config{
		ProcessKey:     "board-watch",
		NoSelfUpgrade:  noSelfUpgrade,
		BinaryName:     "amq-board",
		RunningVersion: version,
		StateDir:       stateDir,
		Logger:         boardLog(logf),
	})
}

// boardServeStatePaths supplies both files for a stopped serve's process key.
func boardServeStatePaths(stateDir string, pid int) (state, lock string) {
	return selfupgrade.StatePaths(stateDir, fmt.Sprintf("board-serve.%d", pid))
}

// newBoardServeController builds one PID-keyed serve controller contracted
// by R6 so concurrent serves cannot race over the same undo record.
func newBoardServeController(stateDir string, pid int, noSelfUpgrade bool, logf func(string, ...any)) *selfupgrade.Controller {
	return selfupgrade.NewController(selfupgrade.Config{
		ProcessKey:     fmt.Sprintf("board-serve.%d", pid),
		NoSelfUpgrade:  noSelfUpgrade,
		BinaryName:     "amq-board",
		RunningVersion: version,
		StateDir:       stateDir,
		Logger:         boardLog(logf),
	})
}

// boardLog adapts an amq-board printf-style logger to the standard library
// *log.Logger the Controller expects. The logger writes to the same writer
// the loop uses; nil is a silent writer.
func boardLog(logf func(string, ...any)) *log.Logger {
	return log.New(boardLogWriter{logf: logf}, "", 0)
}

type boardLogWriter struct{ logf func(string, ...any) }

func (w boardLogWriter) Write(p []byte) (int, error) {
	if w.logf != nil {
		w.logf("%s", p)
	}
	return len(p), nil
}

var _ io.Writer = boardLogWriter{}

// boardStoreStateDir resolves the watch state directory from a board.Store.
// Equivalent to NewStore's construction, but tolerates the empty store that
// the no-child tests inject by returning the temporary directory they own.
func boardStoreStateDir(projectBaseRoot string) string {
	if projectBaseRoot == "" {
		return ""
	}
	return filepath.Join(projectBaseRoot, "extensions", "board")
}

// maybeRefresh is the watch's between-passes call site for self-refresh
// (spec R1/R2). It runs at most once per loop iteration after a pass,
// and is rate-limited both by Check's own disk writes and by the
// controller's held/refusal caching. The watch's safe point is this exact
// moment: the just-finished pass released every store/evidence/notify lock,
// no in-flight queue action is owned by us, and no source read has
// unfinished business. The normal stop for the watch ends a running
// transcript child: there is no acceptance window to close and no handler is
// left running.
//
// On Ready: Arm (the durable attempt that bounds one drain per candidate),
// then Replace with nextWatchArgs and the running env. A returned Replace
// logs once and the loop continues on the running image; the held attempt
// then refuses retry for AttemptMaxAge.
func (d *boardRefreshDriver) ready(now time.Time) (selfupgrade.Decision, bool) {
	dec, fresh := d.tick(now)
	if !fresh || dec.State != selfupgrade.StateReady || !d.settled {
		return selfupgrade.Decision{}, false
	}
	return dec, true
}

// nextWatchArgs returns the arguments for the next release of a running watch:
// argv without --init, which refuses the board that exists now. A metrics file
// can have any name, so the value of --metrics-out stays.
func nextWatchArgs(argv []string) []string {
	next := make([]string, 0, len(argv))
	for i, arg := range argv {
		name, _, _ := strings.Cut(arg, "=")
		isValue := i > 0 && (argv[i-1] == "-metrics-out" || argv[i-1] == "--metrics-out")
		if (name == "-init" || name == "--init") && !isValue {
			continue
		}
		next = append(next, arg)
	}
	return next
}

func (s *eventScheduler) maybeRefresh(now time.Time) {
	if s.refresh == nil {
		return
	}
	dec, ready := s.refresh.ready(now)
	if !ready {
		return
	}
	s.run.stopTranscripts()
	env := os.Environ()
	if err := s.refresh.replaceWithArmedAttempt(dec, nextWatchArgs(os.Args), env); err != nil {
		if s.log != nil {
			s.log("amq-board: refresh deferred: %v", err)
		}
		return
	}
	// Replace on success never returns. The log line is informational for
	// an unfortunate short-circuit test environment.
	if s.log != nil {
		s.log("amq-board: refreshed to %s at pid %d", dec.Candidate.EmbeddedVersion, os.Getpid())
	}
}
