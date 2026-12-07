package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

const (
	upRefreshExitCode   = 75
	envRemoteSupervised = "AMQ_REMOTE_SUPERVISED"
)

type refreshController interface {
	Check(time.Time) selfupgrade.Decision
	Arm(selfupgrade.ImageEvidence, time.Time) error
	Replace(time.Time, []string, []string) error
	Settle(time.Time) error
	Status() selfupgrade.Status
	SetWaitingOn(string)
}

type remoteRefresh struct {
	controller refreshController
	quiet      func() (bool, string)
	now        func() time.Time

	mu          sync.Mutex
	observation *selfupgrade.Status
	settleError string
}

func newRemoteRefresh(controller refreshController, quiet func() (bool, string)) *remoteRefresh {
	return &remoteRefresh{controller: controller, quiet: quiet, now: time.Now}
}

func newRemoteRefreshController(stateDir string, noSelfUpgrade bool) *remoteRefresh {
	controller := selfupgrade.NewController(selfupgrade.Config{
		ProcessKey: "remote", BinaryName: "amq-remote", RunningVersion: version,
		StateDir: stateDir, NoSelfUpgrade: noSelfUpgrade,
	})
	return newRemoteRefresh(controller, nil)
}

// refreshStatus snapshots the bounded status for IPC; it never aliases the
// interactive Controller's mutable observation.
func (r *remoteRefresh) refreshStatus() {
	if r != nil {
		status := r.controller.Status()
		r.mu.Lock()
		r.observation = &status
		r.mu.Unlock()
	}
}

func (r *remoteRefresh) ipcStatus() *selfupgrade.Status {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	status := r.observation
	return status
}

// tick selects a refresh safe point only after a persisted Arm succeeds.
// The ordinary endpoint and carrier shutdown remains the correctness bound.
func (r *remoteRefresh) tick() bool {
	if r == nil || r.controller == nil {
		return false
	}
	now := r.now()
	decision := r.controller.Check(now)
	busy, what := false, ""
	if r.quiet != nil {
		busy, what = r.quiet()
	}
	r.controller.SetWaitingOn(what)
	if busy || decision.State != selfupgrade.StateReady {
		return false
	}
	return r.controller.Arm(decision.Candidate, now) == nil
}

func (r *remoteRefresh) poll(settled, retrySettle *bool) bool {
	if !*settled {
		// Until its first clean poll passes, no Arm is due. A failed Settle
		// retries only here (every 30s), not on every regular tick.
		if !*retrySettle {
			r.refreshStatus()
			return false
		}
		*settled = r.settle()
		if *settled {
			*retrySettle = false
		}
		return false
	}
	armed := r.tick()
	r.refreshStatus()
	return armed
}

func (r *remoteRefresh) settleAfterCleanTick(clean bool, settled, retrySettle *bool) {
	if !clean || *settled || *retrySettle {
		return
	}
	if r.settle() {
		*settled = true
	} else {
		*retrySettle = true
	}
}

func (r *remoteRefresh) settle() bool {
	if r == nil || r.controller == nil {
		return false
	}
	if err := r.controller.Settle(r.now()); err != nil {
		r.mu.Lock()
		if r.settleError != err.Error() {
			r.settleError = err.Error()
			selfUpgradeLogger.Error("settle replacement attempt: %v", err)
		}
		r.mu.Unlock()
		r.refreshStatus()
		return false
	}
	r.refreshStatus()
	return true
}

func (r *remoteRefresh) replaceUp() error {
	if r == nil || r.controller == nil {
		return selfupgrade.ErrNoArmedAttempt
	}
	return r.controller.Replace(r.now(), os.Args, os.Environ())
}

func (r *remoteRefresh) replaceStandalone() error {
	if r == nil || r.controller == nil {
		return selfupgrade.ErrNoArmedAttempt
	}
	return r.controller.Replace(r.now(), os.Args, os.Environ())
}

func supervisedRemote() bool { return os.Getenv(envRemoteSupervised) == "1" }

func supervisedRemoteEnv(env []string, locator string) []string {
	if env == nil {
		env = os.Environ()
	}
	out := make([]string, 0, len(env)+2)
	for _, entry := range env {
		if strings.HasPrefix(entry, envRemoteSupervised+"=") || strings.HasPrefix(entry, selfupgrade.EnvInstalledImage+"=") {
			continue
		}
		out = append(out, entry)
	}
	return append(out, envRemoteSupervised+"=1", selfupgrade.EnvInstalledImage+"="+locator)
}

type selfUpgradeLog struct {
	mu     sync.Mutex
	stderr io.Writer
}

func (l *selfUpgradeLog) Error(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = fmt.Fprintf(l.stderr, "amq-remote: "+format+"\n", args...)
}

var selfUpgradeLogger = &selfUpgradeLog{stderr: os.Stderr}
