package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

func TestWatchRefreshTimerNeverSpinsAfterRecentAcquiredCheck(t *testing.T) {
	T0 := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	now := T0
	ctrl := &recordingRefreshController{decision: selfupgrade.Decision{State: selfupgrade.StateUnavailable}}
	d := newServeRefreshDriver(ctrl, t.Logf)
	events := make(chan string, 1)
	s := &eventScheduler{now: func() time.Time { return now }, refresh: d,
		run: &syncRun{}, events: events,
		acquire: func(context.Context) (board.Snapshot, error) { return board.Snapshot{}, nil },
		root:    func() (boardContext, error) { return boardContext{}, nil },
	}
	var delays []time.Duration
	t.Cleanup(func() {
		for _, delay := range delays {
			if delay <= 0 {
				t.Errorf("watch got non-positive refresh delay %v", delay)
			}
		}
		if len(delays) < 3 {
			t.Errorf("watch timer calls = %d, want at least three", len(delays))
		}
	})
	ctx, stop := context.WithCancel(context.Background())
	s.timer = func(delay time.Duration) (<-chan time.Time, func()) {
		delays = append(delays, delay)
		switch len(delays) {
		case 1:
			now = T0.Add(boardSelfUpgradeTimer - 10*time.Second)
			events <- "mailbox change"
		case 2:
			now = T0.Add(boardSelfUpgradeTimer)
		case 8:
			stop()
		}
		return time.After(time.Millisecond), func() {}
	}
	s.await(ctx)
}

type settleRetryController struct {
	recordingRefreshController
	failed int
}

func (c *settleRetryController) Settle(at time.Time) error {
	if c.failed == 0 {
		c.failed++
		return errors.New("settle attempt incomplete")
	}
	return c.recordingRefreshController.Settle(at)
}

func TestFailedSettleRetriesAndCannotArm(t *testing.T) {
	for _, face := range []string{"watch", "serve"} {
		t.Run(face, func(t *testing.T) {
			now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
			ctrl := &settleRetryController{recordingRefreshController: recordingRefreshController{decision: selfupgrade.Decision{State: selfupgrade.StateReady, Candidate: refreshFixtureCandidate}}}
			d := newServeRefreshDriver(ctrl, t.Logf)
			d.settle(now)
			s := &eventScheduler{run: &syncRun{}, refresh: d}
			s.maybeRefresh(now)
			if len(ctrl.arms) != 0 || ctrl.replaces != 0 {
				t.Fatal("failed settlement armed or replaced")
			}
			if ctrl.settles != 0 || d.settled {
				t.Fatal("failed settlement marked settled")
			}
			d.settle(now.Add(boardSelfUpgradeInterval))
			if ctrl.settles != 1 || !d.settled {
				t.Fatal("successful settlement did not retry exactly once")
			}
			if _, ready := d.ready(now.Add(boardSelfUpgradeInterval)); !ready {
				t.Fatal("successful settlement left the refresh gate closed")
			}
			d.settle(now.Add(time.Hour))
			if ctrl.settles != 1 {
				t.Fatal("successful settlement repeated")
			}
		})
	}
}

func TestStoppedServeRemovesItsUpgradeFilesButLiveSurvive(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home, err := amqhome.EnsureDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "board")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	stopped, live := 7191, os.Getpid()
	for _, pid := range []int{stopped, live} {
		state, lock := boardServeStatePaths(dir, pid)
		for _, path := range []string{state, lock} {
			if err := os.WriteFile(path, []byte("owned state\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	removeServeFile(stopped)
	state, lock := boardServeStatePaths(dir, stopped)
	for _, path := range []string{state, lock} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("stopped file %s was not removed: %v", path, err)
		}
	}
	state, lock = boardServeStatePaths(dir, live)
	for _, path := range []string{state, lock} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("live file %s was removed: %v", path, err)
		}
	}
}
