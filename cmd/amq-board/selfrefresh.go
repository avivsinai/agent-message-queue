package main

// Shared phrasing for self-refresh across the board watch and the board
// page process family; the actual checks live in package selfupgrade.
//
// Both faces build a selfupgrade.Controller from the running invocation and
// the store's directory, and run the rulings R1/R2 cadence: at a quiet
// moment Check; when ready Arm; perform the normal stop; Replace with the
// running argv/env; if Replace returns, keep going on the running image.
// Settle is reported after the first clean pass on the new image.
//
// The watch's safe point is between two acquisition passes and after any
// pending floor notifications, before the next timer wait. The serve's safe
// point is zero admitted HTTP handlers, with the listener descriptor (and
// only the listener descriptor) handed to the next image. Live work is not
// retried after a refresh; the normal stop semantics apply.

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

// boardSelfUpgradeInterval matches the watch's existing 30 s self-upgrade
// poll cadence (and the slice-1 contract). Every face Check never runs more
// often than this and is additionally gated by the wait's own cadence.
const boardSelfUpgradeInterval = 30 * time.Second

// boardSelfUpgradeTimer is the periodic cadence for both faces. A slower
// timer is re-checked only when a pass or an event happened to fire earlier
// — the controller Check is rate-limited independently above.
const boardSelfUpgradeTimer = 5 * time.Minute

// boardRefreshDriver couples one Controller to one loop. now and exec are
// exposed as fields so the no-child tests, in the keepalive's pattern, can
// inject the time source and an image-exec capturer without ever starting a
// subprocess. The controller's own Replace seam is reused; this driver only
// sequences the per-loop steps and rate-limits the Check.
type boardRefreshDriver struct {
	ctrl    *selfupgrade.Controller
	process string // for log lines, e.g. "watch" or "serve"
	logf    func(string, ...any)
	now     func() time.Time

	lastCheck time.Time
	lastTimer time.Time
	lastState selfupgrade.State

	// Optional capture seam for tests. Production code passes the running
	// os.Args[++] and the post-stop environment here via the Replace
	// closure; signature mirrors the runtime of Arm+Replace: the decision
	// whose candidate arms the attempt, the argv/env the next image
	// inherits. This closure is the only path to the underlying exec.
	replace func(dec selfupgrade.Decision, now time.Time, argv, env []string) error
}

func (d *boardRefreshDriver) settle(now time.Time) {
	if d.ctrl == nil {
		return
	}
	if err := d.ctrl.Settle(now); err != nil && d.logf != nil {
		d.logf("self-upgrade settle: %v", err)
	}
}

// tick returns (decision, allowed-to-replace-now). Called at a quiet moment
// on either the watch or the serve loop; the gate here is the rate-limit.
// When no check is due this tick returns the previously held decision so
// the caller can still respect a held refusal without re-reading the disk.
func (d *boardRefreshDriver) tick(now time.Time) (selfupgrade.Decision, bool) {
	if d.ctrl == nil {
		return selfupgrade.Decision{}, false
	}
	dueTimer := d.lastTimer.IsZero() || now.Sub(d.lastTimer) >= boardSelfUpgradeTimer
	dueRate := d.lastCheck.IsZero() || now.Sub(d.lastCheck) >= boardSelfUpgradeInterval
	if !dueTimer && !dueRate {
		return selfupgrade.Decision{State: d.lastState}, false
	}
	dec := d.ctrl.Check(now)
	d.lastCheck = now
	if dueTimer {
		d.lastTimer = now
	}
	d.lastState = dec.State
	return dec, true
}

// replaceWithArmedAttempt is the single entry point tests and the loop
// call after a Ready tick. The closure receives the decision (so the
// Arm candidate is the same one checked), the now the caller passed
// (rate-limit already applied), and the argv/env the driver is wired
// to export. Returning the error means the caller keeps running the
// old image; a successful exec never returns.
func (d *boardRefreshDriver) replaceWithArmedAttempt(dec selfupgrade.Decision, argv, env []string) error {
	if d.ctrl == nil {
		return nil
	}
	if d.replace == nil {
		return errors.New("self-refresh driver has no executor")
	}
	return d.replace(dec, d.now(), argv, env)
}

// armAndReplace is the production Replace closure for both faces: Arm the
// candidate inside the same critical section the controller exposes, then
// Replace with the same argv/env. The controller re-validates refs,
// eligibility and the kill switch at exec time. argv/env come from the
// caller — the watch hands the running os.Args+os.Environ, the serve hands
// the running os.Args+os.Environ with the hand-over descriptor entry — so
// the next image inherits exactly those, not a fresh snapshot of the
// environment that may have moved between the check and the exec.
func armAndReplace(ctrl *selfupgrade.Controller) func(dec selfupgrade.Decision, now time.Time, argv, env []string) error {
	return func(dec selfupgrade.Decision, now time.Time, argv, env []string) error {
		if err := ctrl.Arm(dec.Candidate, now); err != nil {
			return err
		}
		return ctrl.Replace(now, argv, env)
	}
}

// newBoardWatchController builds the watch controller contracted by the
// spec. The store directory is the state directory of the watch so the
// record and attempts live beside the publish state it owns.
func newBoardWatchController(stateDir string, logf func(string, ...any)) *selfupgrade.Controller {
	return selfupgrade.NewController(selfupgrade.Config{
		ProcessKey:     "board-watch",
		BinaryName:     "amq-board",
		RunningVersion: version,
		StateDir:       stateDir,
		Logger:         boardLog(logf),
	})
}

// newBoardServeController builds the serve controller contracted by R6.
// Each running instance has its own key so two serves sharing a state
// directory (and the shared ~ file) never race over one record.
func newBoardServeController(stateDir string, pid int, logf func(string, ...any)) *selfupgrade.Controller {
	return selfupgrade.NewController(selfupgrade.Config{
		ProcessKey:     fmt.Sprintf("board-serve.%d", pid),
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
// no subprocess is alive, no in-flight queue action is owned by us, and no
// source read has unfinished business. The normal stop for the watch is
// nothing: there is no acceptance window to close and no handler is left
// running — ctx cancellation via Replace covers the common exec path.
//
// On Ready: Arm (the durable attempt that bounds one drain per candidate),
// then Replace with the running os.Args and env. A returned Replace logs
// once and the loop continues on the running image; the held attempt then
// refuses retry for AttemptMaxAge.
func (s *eventScheduler) maybeRefresh(now time.Time) {
	if s.refresh == nil {
		return
	}
	dec, _ := s.refresh.tick(now)
	if dec.State != selfupgrade.StateReady {
		return
	}
	env := os.Environ()
	if err := s.refresh.replaceWithArmedAttempt(dec, os.Args, env); err != nil {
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
