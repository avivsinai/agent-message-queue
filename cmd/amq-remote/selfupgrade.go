package main

import (
	"errors"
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
	busy, what := false, ""
	if r.quiet != nil {
		busy, what = r.quiet()
	}
	r.controller.SetWaitingOn(what)
	if busy {
		return false
	}
	decision := r.controller.Check(now)
	if decision.State != selfupgrade.StateReady {
		return false
	}
	return r.controller.Arm(decision.Candidate, now) == nil
}

func (r *remoteRefresh) poll() bool {
	armed := r.tick()
	r.refreshStatus()
	return armed
}

func (r *remoteRefresh) settleAfterCleanTick(clean bool, settled *bool) {
	if clean && !*settled {
		*settled = true
		r.settle()
	}
}

func (r *remoteRefresh) settle() {
	if r == nil || r.controller == nil {
		return
	}
	if err := r.controller.Settle(r.now()); err != nil {
		selfUpgradeLogger.Error("settle replacement attempt: %v", err)
	}
	r.refreshStatus()
}

func (r *remoteRefresh) replaceUp() error {
	if r == nil || r.controller == nil {
		return selfupgrade.ErrNoArmedAttempt
	}
	return r.controller.Replace(r.now(), os.Args, os.Environ())
}

func (r *remoteRefresh) replaceStandalone() {
	if r == nil || r.controller == nil {
		return
	}
	if err := r.controller.Replace(r.now(), os.Args, os.Environ()); err != nil {
		selfUpgradeLogger.Error("installed release replacement did not apply; continuing on running image: %v", err)
	}
}

func isOrdinarySwapReadFailure(err error) bool {
	if err == nil || errors.Is(err, selfupgrade.ErrNoArmedAttempt) {
		return false
	}
	return strings.Contains(err.Error(), ".selfupgrade.")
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
