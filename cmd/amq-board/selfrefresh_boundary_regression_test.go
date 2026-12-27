//go:build darwin || linux

package main

// Regressions for the staff HOLD on the preceding board refresh head. These
// execute production entry points and transition helper calls; no fixture
// reproduces controller or admission behavior in a test-only loop.

import (
	"context"
	"errors"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSelfRefreshFlagAcceptedByBothCommands(t *testing.T) {
	for _, args := range [][]string{{"serve", "--no-self-upgrade", "--help"}, {"sync", "--watch", "--no-self-upgrade", "--help"}} {
		if rc := run(args); rc != 0 {
			t.Errorf("%s rejected switch, exit %d", args[0], rc)
		}
	}
}
func TestWatchReturnedReplaceCannotReuseStaleDecision(t *testing.T) {
	now := time.Unix(1700000000, 0)
	ctrl := &recordingRefreshController{decision: selfupgrade.Decision{State: selfupgrade.StateReady, Candidate: refreshFixtureCandidate}, replaceErr: errors.New("returned exec")}
	d := newServeRefreshDriver(ctrl, t.Logf)
	d.now = func() time.Time { return now }
	d.settle(now) // The preceding clean observation settles before Arm.
	s := eventScheduler{refresh: d}
	s.maybeRefresh(now)
	s.maybeRefresh(now.Add(time.Second))
	if len(ctrl.arms) != 1 || ctrl.replaces != 1 {
		t.Fatalf("Arm=%d Replace=%d last-candidate-empty=%v", len(ctrl.arms), ctrl.replaces, ctrl.arms[len(ctrl.arms)-1].Size == 0)
	}
}

// Seen in review: a watch started with --init gave --init to the next release,
// which refused the board that existed and ended.
func TestWatchUpgradeKeepsEveryArgumentButInit(t *testing.T) {
	argv := os.Args
	t.Cleanup(func() { os.Args = argv })
	now := time.Unix(1700000000, 0)
	for _, c := range []struct{ start, next []string }{
		{[]string{"amq-board", "sync", "--watch", "--init", "--as", "floor"}, []string{"amq-board", "sync", "--watch", "--as", "floor"}},
		{[]string{"amq-board", "sync", "-init", "--watch"}, []string{"amq-board", "sync", "--watch"}},
		{[]string{"amq-board", "sync", "--init=true", "--watch"}, []string{"amq-board", "sync", "--watch"}},
		{[]string{"amq-board", "sync", "--watch", "--metrics-out", "--init"}, []string{"amq-board", "sync", "--watch", "--metrics-out", "--init"}},
	} {
		os.Args = c.start
		ctrl := &recordingRefreshController{decision: selfupgrade.Decision{State: selfupgrade.StateReady, Candidate: refreshFixtureCandidate}}
		d := newServeRefreshDriver(ctrl, t.Logf)
		d.settle(now)
		(&eventScheduler{refresh: d}).maybeRefresh(now)
		if !slices.Equal(ctrl.argv, c.next) {
			t.Errorf("watch %q upgrades with %q, want %q", c.start, ctrl.argv, c.next)
		}
	}
}

func TestWatchTimerNeverOverridesMinimumCheckGap(t *testing.T) {
	now := time.Unix(1700000000, 0)
	d := newServeRefreshDriver(&recordingRefreshController{}, nil)
	d.tick(now)
	d.tick(now.Add(299 * time.Second))
	_, checked := d.tick(now.Add(300 * time.Second))
	if checked {
		t.Fatal("checked twice one second apart")
	}
}

type refreshArmObserver struct {
	recordingRefreshController
	atArm func()
}

func (c *refreshArmObserver) Arm(e selfupgrade.ImageEvidence, now time.Time) error {
	c.atArm()
	return c.recordingRefreshController.Arm(e, now)
}
func TestListenerRemainsCloseOnExecThroughArm(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	index := func() map[uint64]bool {
		fds := map[uint64]bool{}
		for fd := uint64(3); fd < 1024; fd++ {
			v, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFD, 0)
			if e == 0 && v&syscall.FD_CLOEXEC == 0 {
				fds[fd] = true
			}
		}
		return fds
	}
	before := index()
	added := 0
	ctrl := &refreshArmObserver{atArm: func() {
		for fd := range index() {
			if !before[fd] {
				added++
			}
		}
	}}
	ctrl.replaceErr = errors.New("returned exec")
	srv := &http.Server{}
	next, _, _ := stepBoardServeRefresh(serveRefreshInput{srv: &srv, ln: ln, admitted: newServeAdmissions(), dec: selfupgrade.Decision{State: selfupgrade.StateReady, Candidate: refreshFixtureCandidate}, refresh: newServeRefreshDriver(ctrl, t.Logf), logf: t.Logf, drainTimeout: time.Second})
	if next != nil {
		_ = next.Close()
	}
	if added != 0 {
		t.Fatalf("%d newly inheritable descriptor(s) before Arm returned", added)
	}
}
func TestAcceptedConnectionCannotEnterAfterStop(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := newServeAdmissions()
	accepted, entered, finish := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer close(finish)
	srv := &http.Server{ConnState: func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			close(accepted)
		}
	}, Handler: a.wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { close(entered); <-finish }))}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	conn, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	waitSignal(t, accepted)
	var atArm int32
	ctrl := &refreshArmObserver{atArm: func() { atArm = a.count() }}
	ctrl.replaceErr = errors.New("returned exec")
	next, _, _ := stepBoardServeRefresh(serveRefreshInput{srv: &srv, ln: ln, admitted: a, dec: selfupgrade.Decision{State: selfupgrade.StateReady, Candidate: refreshFixtureCandidate}, refresh: newServeRefreshDriver(ctrl, t.Logf), logf: t.Logf, drainTimeout: time.Second, receiveStopped: func() {
		<-done
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://board.test/", nil)
		if err := req.Write(conn); err != nil {
			t.Fatal(err)
		}
		select {
		case <-entered:
		case <-time.After(300 * time.Millisecond):
		}
	}})
	if next != nil {
		defer func() { _ = next.Close() }()
	}
	if atArm != 0 {
		t.Fatalf("Arm ran with %d active HTTP handler", atArm)
	}
	response := readHTTPResponse(t, conn)
	if !strings.Contains(response, "503 Service Unavailable") || !strings.Contains(response, "Retry-After: 1") {
		t.Fatalf("late accepted request was not refused with retry guidance: %q", response)
	}
	select {
	case <-entered:
		t.Fatal("late accepted request reached the handler")
	default:
	}
}

func TestFromStoreRunsAfterFlagsOnlyForLongLivedCommands(t *testing.T) {
	resetCollectorPercent(t)
	original := boardRunFromStore
	t.Cleanup(func() { boardRunFromStore = original })
	called := 0
	boardRunFromStore = func(string) error {
		called++
		return errors.New("fixture unavailable")
	}
	t.Setenv("PATH", t.TempDir())
	for _, args := range [][]string{{"serve", "--help"}, {"sync", "--watch", "--help"}, {"sync"}, {"sync", "--watch", "--notify=owner"}} {
		before := called
		_, _ = captureTestOutput(t, func() { _ = run(args) })
		if called != before {
			t.Errorf("%v unexpectedly entered the version store", args)
		}
	}
	for _, args := range [][]string{{"serve"}, {"sync", "--watch"}} {
		before := called
		_, stderr := captureTestOutput(t, func() { _ = run(args) })
		if called != before+1 {
			t.Errorf("%v did not enter the version store exactly once", args)
		}
		if !strings.Contains(stderr, "amq-board: keeps running from the installed image: fixture unavailable") {
			t.Errorf("%v lacks continuation reason: %q", args, stderr)
		}
	}
}
