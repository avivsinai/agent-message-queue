package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

func TestPageServerBusyIncludesUnreadCompletedOutcome(t *testing.T) {
	srv := &pageServer{pages: map[string]*localPage{}}
	page := registerPage("http://localhost", "test", []byte("challenge"), func(pageResult) (string, error) { return "yes", nil })
	st := srv.add(page)
	if _, reason := srv.Busy(); !strings.Contains(reason, "page") {
		t.Fatalf("live page: %q", reason)
	}
	page.once.Do(func() {
		page.message, _ = page.finish(pageResult{})
		page.ok = true
		close(page.done)
	})
	if _, reason := srv.Busy(); !strings.Contains(reason, "outcome") {
		t.Fatalf("unread result: %q", reason)
	}
	outcome, err := srv.wait(st.Token, time.Second)
	if err != nil || !outcome.OK || !outcome.Done {
		t.Fatalf("wait: %+v, %v", outcome, err)
	}
	if busy, _ := srv.Busy(); busy {
		t.Fatal("consumed outcome remains busy")
	}
}

type remoteRefreshControllerStub struct {
	status    selfupgrade.Status
	decision  selfupgrade.Decision
	settles   atomic.Int32
	checks    atomic.Int32
	arms      atomic.Int32
	settleErr error
}

func (s *remoteRefreshControllerStub) Check(time.Time) selfupgrade.Decision {
	s.checks.Add(1)
	return s.decision
}
func (s *remoteRefreshControllerStub) Arm(selfupgrade.ImageEvidence, time.Time) error {
	s.arms.Add(1)
	return nil
}
func (s *remoteRefreshControllerStub) Replace(time.Time, []string, []string) error {
	return selfupgrade.ErrNoArmedAttempt
}
func (s *remoteRefreshControllerStub) Settle(time.Time) error {
	s.settles.Add(1)
	return s.settleErr
}
func (s *remoteRefreshControllerStub) Status() selfupgrade.Status { return s.status }
func (s *remoteRefreshControllerStub) SetWaitingOn(string)        {}

func TestServeSettlesOnceAfterCleanRegularTick(t *testing.T) {
	controller := &remoteRefreshControllerStub{status: selfupgrade.Status{Enabled: true, CandidateVersion: "1.1.0"}}
	refresh := newRemoteRefresh(controller, nil)
	settled, retrySettle := false, false
	refresh.settleAfterCleanTick(false, &settled, &retrySettle)
	if settled || controller.settles.Load() != 0 {
		t.Fatal("dirty tick settled")
	}
	controller.settleErr = errors.New("busy handoff write")
	refresh.settleAfterCleanTick(true, &settled, &retrySettle)
	if settled || !retrySettle || controller.settles.Load() != 1 {
		t.Fatal("failed settle did not stay retryable")
	}
	refresh.settleAfterCleanTick(true, &settled, &retrySettle)
	if controller.settles.Load() != 1 {
		t.Fatal("regular tick retried settle")
	}
	refresh.poll(&settled, &retrySettle)
	observed := refresh.ipcStatus()
	if settled || !retrySettle || controller.checks.Load() != 1 || controller.arms.Load() != 0 || observed == nil || observed.CandidateVersion != "1.1.0" {
		t.Fatalf("failed-settle poll = settled %v retry %v checks=%d arms=%d status=%+v; want observation, retry, and no Arm", settled, retrySettle, controller.checks.Load(), controller.arms.Load(), observed)
	}
	if refresh.poll(&settled, &retrySettle) || controller.checks.Load() != 2 || controller.arms.Load() != 0 {
		t.Fatalf("persistent Settle failure suppressed observation or armed: checks=%d arms=%d", controller.checks.Load(), controller.arms.Load())
	}
	controller.settleErr = nil
	refresh.settleAfterCleanTick(false, &settled, &retrySettle)
	refresh.poll(&settled, &retrySettle)
	if !settled || retrySettle || controller.checks.Load() != 3 || controller.arms.Load() != 0 {
		t.Fatalf("poll did not observe and retry settlement: settled=%v retry=%v checks=%d arms=%d", settled, retrySettle, controller.checks.Load(), controller.arms.Load())
	}
	for range []int{1, 2} {
		refresh.settleAfterCleanTick(true, &settled, &retrySettle)
	}
	if controller.settles.Load() != 4 {
		t.Fatalf("settles = %d, want failure then success", controller.settles.Load())
	}
}

func TestStandaloneReplacementFailureRunsAgain(t *testing.T) {
	runs := 0
	code, err := serveStandalone(func() serveRunResult {
		runs++
		if runs == 1 {
			return serveRunResult{replace: func() error { return errors.New("verification refused") }}
		}
		return serveRunResult{}
	})
	if err != nil || code != 0 || runs != 2 {
		t.Fatalf("code=%d err=%v runs=%d, want a second run", code, err, runs)
	}
}

func TestRemoteRefreshChecksBeforeBusyDefersArm(t *testing.T) {
	controller := &remoteRefreshControllerStub{decision: selfupgrade.Decision{State: selfupgrade.StateReady}}
	busy := true
	refresh := newRemoteRefresh(controller, func() (bool, string) { return busy, "live turn" })
	settled, retrySettle := true, false
	if refresh.poll(&settled, &retrySettle) || controller.checks.Load() != 1 || controller.arms.Load() != 0 {
		t.Fatalf("busy poll: checks=%d arms=%d", controller.checks.Load(), controller.arms.Load())
	}
	busy = false
	if !refresh.poll(&settled, &retrySettle) || controller.checks.Load() != 2 || controller.arms.Load() != 1 {
		t.Fatalf("quiet poll: checks=%d arms=%d", controller.checks.Load(), controller.arms.Load())
	}
}

func TestIPCOneLineRefreshStatusIsAObservation(t *testing.T) {
	root := shortHome(t)
	server, err := ipc.Listen(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(ctx) }()
	defer func() { cancel(); <-done }()
	controller := &remoteRefreshControllerStub{status: selfupgrade.Status{State: selfupgrade.StateNone}}
	refresh := newRemoteRefresh(controller, nil)
	refresh.refreshStatus()
	server.SetSelfUpgrade(refresh.ipcStatus)
	observed, _, err := ipc.EndpointFeatures(root)
	if err != nil || observed.SelfUpgrade == nil || observed.SelfUpgrade.State != selfupgrade.StateNone {
		t.Fatalf("observation = %+v, %v", observed, err)
	}
	controller.status.State = selfupgrade.StateHeld
	if observed.SelfUpgrade.State != selfupgrade.StateNone {
		t.Fatal("IPC result aliases the live Controller status")
	}
}

func TestPageServerBusyIgnoresAnExpiredDonePage(t *testing.T) {
	srv := &pageServer{pages: map[string]*localPage{}}
	page := &localPage{deadline: time.Now().Add(-time.Second), done: make(chan struct{})}
	close(page.done)
	// Seed a page that expired after registration: add deliberately prunes
	// an already-expired page before a caller can reach this hold predicate.
	srv.pages["expired"] = page
	if busy, _ := srv.Busy(); busy {
		t.Fatal("expired completed page blocks refresh")
	}
	srv.callbacks.Add(1)
	if busy, _ := srv.Busy(); !busy {
		t.Fatal("executing callback did not block refresh")
	}
}

func TestStableSupervisedEnvironmentExplicitlyBuildsRequiredVariables(t *testing.T) {
	t.Setenv("UNRELATED_REMOTE_TEST_VALUE", "kept")
	t.Setenv(envRemoteSupervised, "")
	t.Setenv(selfupgrade.EnvInstalledImage, "untrusted")
	got := supervisedRemoteEnv(os.Environ(), "/stored/amq-remote")
	found := map[string]string{}
	wantLocator := "/stored/amq-remote"
	for _, entry := range got {
		key, value, _ := strings.Cut(entry, "=")
		found[key] = value
	}
	if found[envRemoteSupervised] != "1" || found[selfupgrade.EnvInstalledImage] != wantLocator || found["UNRELATED_REMOTE_TEST_VALUE"] != "kept" {
		t.Fatalf("supervised=%q installed=%q want installed=%q unrelated=%q", found[envRemoteSupervised], found[selfupgrade.EnvInstalledImage], wantLocator, found["UNRELATED_REMOTE_TEST_VALUE"])
	}
}
