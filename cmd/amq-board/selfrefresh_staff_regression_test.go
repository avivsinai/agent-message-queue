//go:build darwin || linux

package main

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

func TestWatchPassPublishesSelfRefreshCapability(t *testing.T) {
	t.Parallel()
	run, _ := watchFixture(t)
	state, err := run.pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !state.Input.SelfRefresh {
		t.Fatal("watch publication omits self-refresh capability")
	}
	read, err := run.store.ReadView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !read.Input.SelfRefresh {
		t.Fatal("stored publication omits self-refresh capability")
	}
}

func TestServeDoesNotUseStaleDecisionDuringMinimumCheckGap(t *testing.T) {
	t.Parallel()
	now := time.Unix(1700000000, 0)
	ctrl := &recordingRefreshController{decision: selfupgrade.Decision{State: selfupgrade.StateReady, Candidate: refreshFixtureCandidate}}
	d := newServeRefreshDriver(ctrl, t.Logf)
	dec, fresh := d.tick(now)
	if !fresh || dec.State != selfupgrade.StateReady {
		t.Fatal("first check not ready")
	}
	dec, fresh = d.tick(now.Add(time.Second))
	if fresh {
		t.Fatal("rate-limited check reported a fresh decision")
	}
	if dec.State == selfupgrade.StateReady {
		t.Fatal("rate-limited decision retains a ready state without new evidence")
	}
}

func TestPageWorkSharesAdmissionDeadline(t *testing.T) {
	t.Parallel()
	const delay = 50 * time.Millisecond
	const bound = 30 * time.Second
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	admitted := newServeAdmissions()
	entered := make(chan struct{})
	stopped := make(chan struct{})
	server := &http.Server{Handler: admitted.wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-stopped
		time.Sleep(delay)
		w.WriteHeader(http.StatusNoContent)
	}))}
	done := make(chan error, 1)
	go func() {
		err := server.Serve(ln)
		close(stopped)
		done <- err
	}()
	clientDone := make(chan error, 1)
	go func() {
		response, err := http.Get("http://" + ln.Addr().String() + "/page")
		if err == nil {
			err = response.Body.Close()
		}
		clientDone <- err
	}()
	<-entered
	ctrl := &recordingRefreshController{decision: selfupgrade.Decision{State: selfupgrade.StateReady, Candidate: refreshFixtureCandidate}}
	waited := false
	next, _, outcome := stepBoardServeRefresh(serveRefreshInput{
		srv: &server, ln: ln, admitted: admitted,
		dec:     selfupgrade.Decision{State: selfupgrade.StateReady, Candidate: refreshFixtureCandidate},
		refresh: newServeRefreshDriver(ctrl, t.Logf), logf: t.Logf, drainTimeout: bound,
		receiveStopped: func() { <-done },
		waitPageWork: func(left time.Duration) bool {
			waited = true
			if left <= 0 || left > bound-delay {
				t.Errorf("page work received budget %v, want no more than the %v remainder", left, bound-delay)
			}
			return false
		},
	})
	if next != nil {
		defer func() { _ = next.Close() }()
	}
	if outcome != serveResumedOld {
		t.Fatalf("outcome = %v", outcome)
	}
	if !waited {
		t.Fatal("refresh consumed its budget without waiting for page work")
	}
	if len(ctrl.arms) != 0 {
		t.Fatal("page-work timeout reached Arm")
	}
	if err := <-clientDone; err != nil {
		t.Fatal(err)
	}
}

func TestOneShotPassLeavesPublisherCapabilityAbsent(t *testing.T) {
	t.Parallel()
	run, _ := watchFixture(t)
	run.watch = false
	state, err := run.pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if state.Input.SelfRefresh {
		t.Fatal("one-shot publication claims self-refresh capability")
	}
	read, err := run.store.ReadView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if read.Input.SelfRefresh {
		t.Fatal("one-shot publication persisted self-refresh capability")
	}
}

func TestInheritedListenerRefusesStandardIODescriptors(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"0 127.0.0.1:1234", "1 127.0.0.1:1234", "2 127.0.0.1:1234", "-1 127.0.0.1:1234"} {
		if _, err := parseServeListenerFD(raw); err == nil {
			t.Errorf("accepted standard/forged descriptor %q", raw)
		}
	}
}

func TestWatchWaitCapsSlowAcquisitionAtRefreshTimer(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	s := &eventScheduler{nextPass: now.Add(watchSlowPass), nextFloor: now.Add(watchSlowPass), now: func() time.Time { return now.Add(time.Second) }}
	d := newServeRefreshDriver(&recordingRefreshController{}, t.Logf)
	d.lastCheck = now
	s.refresh = d
	if wait := s.waitUntil(now.Add(time.Second)); !wait.Equal(now.Add(boardSelfUpgradeTimer)) {
		t.Fatalf("wait until = %v, want independent refresh wake %v", wait, now.Add(boardSelfUpgradeTimer))
	}
}

func TestRefreshDriverSettlesOnce(t *testing.T) {
	t.Parallel()
	ctrl := &recordingRefreshController{}
	d := newServeRefreshDriver(ctrl, t.Logf)
	d.settle(time.Now())
	d.settle(time.Now().Add(time.Minute))
	if ctrl.settles != 1 {
		t.Fatalf("Settle count = %d, want one", ctrl.settles)
	}
}

func TestShutdownDeadlineReturnsToServingWithoutArmOrReplace(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	admitted := newServeAdmissions()
	entered, release := make(chan struct{}), make(chan struct{})
	oldServer := &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(entered)
		<-release
	})}
	server := oldServer
	var conn net.Conn
	t.Cleanup(func() {
		close(release)
		if conn != nil {
			_ = conn.Close()
		}
		_ = oldServer.Close()
	})
	done := make(chan error, 1)
	go func() { done <- oldServer.Serve(ln) }()
	conn, err = net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("GET / HTTP/1.1\r\nHost: board\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("handler did not start")
	}
	// Bypass the application admission wrapper in this fixture so the live
	// handler blocks http.Server.Shutdown, not the earlier admission drain.
	if got := admitted.count(); got != 0 {
		t.Fatalf("admissions = %d, want 0", got)
	}
	ctrl := &recordingRefreshController{}
	next, _, outcome := stepBoardServeRefresh(serveRefreshInput{
		srv: &server, ln: ln, admitted: admitted,
		dec:     selfupgrade.Decision{State: selfupgrade.StateReady, Candidate: refreshFixtureCandidate},
		refresh: newServeRefreshDriver(ctrl, t.Logf), logf: t.Logf, drainTimeout: 10 * time.Millisecond,
		receiveStopped: func() { <-done },
	})
	if next != nil {
		_ = next.Close()
	}
	if outcome != serveResumedOld {
		t.Fatalf("outcome = %v, want resumed serving", outcome)
	}
	if len(ctrl.arms) != 0 || ctrl.replaces != 0 {
		t.Fatalf("timed out Shutdown reached Arm=%d Replace=%d", len(ctrl.arms), ctrl.replaces)
	}
}
