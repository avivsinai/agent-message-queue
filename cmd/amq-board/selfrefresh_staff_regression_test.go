package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

func TestWatchPassPublishesSelfRefreshCapability(t *testing.T) {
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
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	admitted := newServeAdmissions()
	entered := make(chan struct{})
	server := &http.Server{Handler: admitted.wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		time.Sleep(40 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ln) }()
	clientDone := make(chan error, 1)
	go func() {
		response, err := http.Get("http://" + ln.Addr().String() + "/page")
		if err == nil {
			err = response.Body.Close()
		}
		clientDone <- err
	}()
	<-entered
	const bound = 50 * time.Millisecond
	ctrl := &recordingRefreshController{decision: selfupgrade.Decision{State: selfupgrade.StateReady, Candidate: refreshFixtureCandidate}}
	next, outcome := stepBoardServeRefresh(serveRefreshInput{
		srv: &server, ln: ln, admitted: admitted,
		dec:     selfupgrade.Decision{State: selfupgrade.StateReady, Candidate: refreshFixtureCandidate},
		refresh: newServeRefreshDriver(ctrl, t.Logf), logf: t.Logf, drainTimeout: bound,
		receiveStopped: func() { <-done },
		waitPageWork: func(left time.Duration) bool {
			if left <= 0 || left >= bound/2 {
				t.Errorf("page work received a second budget %v instead of the remainder of %v", left, bound)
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
	if len(ctrl.arms) != 0 {
		t.Fatal("page-work timeout reached Arm")
	}
	if err := <-clientDone; err != nil {
		t.Fatal(err)
	}
}

func TestOneShotPassLeavesPublisherCapabilityAbsent(t *testing.T) {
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

func TestServeConsumesInheritedListenerBeforeRouteFailure(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	file, err := listener.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	if err := clearCloseOnExec(file); err != nil {
		t.Fatal(err)
	}
	t.Setenv(serveRefreshEnvName, fdString(file)+" "+listener.Addr().String())
	t.Setenv("PATH", t.TempDir())
	original := boardRunFromStore
	t.Cleanup(func() { boardRunFromStore = original })
	boardRunFromStore = func(string) error { return nil }
	_, _ = captureTestOutput(t, func() {
		if code := runServe(nil); code == 0 {
			t.Error("missing amq unexpectedly succeeded")
		}
	})
	if _, present := os.LookupEnv(serveRefreshEnvName); present {
		t.Error("inherited listener env survived serve startup")
	}
	if listener, err := inheritServeListener([]string{}); err != nil || listener != nil {
		t.Fatalf("empty listener parse = %v, %v", listener, err)
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, file.Fd(), syscall.F_GETFD, 0); errno == 0 {
		t.Fatal("inherited listener remained open after route refusal")
	}
}

func TestInheritedListenerRefusesStandardIODescriptors(t *testing.T) {
	for _, raw := range []string{"0 127.0.0.1:1234", "1 127.0.0.1:1234", "2 127.0.0.1:1234", "-1 127.0.0.1:1234"} {
		if _, err := parseServeListenerFD(raw); err == nil {
			t.Errorf("accepted standard/forged descriptor %q", raw)
		}
	}
}

func TestWatchWaitCapsSlowAcquisitionAtRefreshTimer(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	s := &eventScheduler{nextPass: now.Add(watchSlowPass), nextFloor: now.Add(watchSlowPass), now: func() time.Time { return now.Add(time.Second) }}
	d := newServeRefreshDriver(&recordingRefreshController{}, t.Logf)
	d.lastTimer = now
	s.refresh = d
	if wait := s.waitUntil(now.Add(time.Second)); !wait.Equal(now.Add(boardSelfUpgradeTimer)) {
		t.Fatalf("wait until = %v, want independent refresh wake %v", wait, now.Add(boardSelfUpgradeTimer))
	}
}

func TestRefreshDriverSettlesOnce(t *testing.T) {
	ctrl := &recordingRefreshController{}
	d := newServeRefreshDriver(ctrl, t.Logf)
	d.settle(time.Now())
	d.settle(time.Now().Add(time.Minute))
	if ctrl.settles != 1 {
		t.Fatalf("Settle count = %d, want one", ctrl.settles)
	}
}
