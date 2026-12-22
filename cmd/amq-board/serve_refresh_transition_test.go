package main

// Regression tests for the real serve refresh transition (ttue, reviewer NO-GO
// d179e9d3). They call stepBoardServeRefresh with real TCP/HTTP admission,
// not an assertion about a copied condition. Replace is injected at the
// existing Controller boundary and never execs a child.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

type recordingRefreshController struct {
	decision selfupgrade.Decision

	mu         sync.Mutex
	arms       []selfupgrade.ImageEvidence
	argv       []string
	env        []string
	replaces   int
	settles    int
	replaceErr error
}

func (c *recordingRefreshController) Check(time.Time) selfupgrade.Decision { return c.decision }
func (c *recordingRefreshController) Arm(candidate selfupgrade.ImageEvidence, _ time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.arms = append(c.arms, candidate)
	return nil
}
func (c *recordingRefreshController) Replace(_ time.Time, argv, env []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.replaces++
	c.argv = append([]string(nil), argv...)
	c.env = append([]string(nil), env...)
	return c.replaceErr
}
func (c *recordingRefreshController) Settle(time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.settles++
	return nil
}

var refreshFixtureCandidate = selfupgrade.ImageEvidence{
	EmbeddedVersion: "99.0.0", Size: 1, SHA256: "test-candidate",
	Platform: "test", Device: 8, Inode: 9,
}

// productionServeResume is exactly the resume branch runServe performs:
// re-enable keep-alives before binding a fresh Serve result channel.
func productionServeResume(srv *http.Server, ln net.Listener) chan error {
	srv.SetKeepAlivesEnabled(true)
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	return served
}

func stopFixtureServe(ln net.Listener, served <-chan error) {
	if ln != nil {
		_ = ln.Close()
	}
	if served != nil {
		select {
		case <-served:
		case <-time.After(time.Second):
		}
	}
}

func TestServeRefreshTimeoutResumesWithoutArming(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := ln.Addr().String()
	admitted := newServeAdmissions()
	started := make(chan struct{})
	var startedOnce sync.Once
	release := make(chan struct{})
	srv := &http.Server{Handler: admitted.wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		startedOnce.Do(func() { close(started) })
		<-release
		w.Header().Set("X-Image", "running")
		_, _ = fmt.Fprint(w, "after-timeout")
	}))}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()

	// This request explicitly closes at its response, precisely like a
	// client ordinary close at request time does. The handler deliberately
	// waits longer than the injected deadline so the drain is real.
	conn := dialAndWriteRequest(t, address, "Connection: close")
	waitSignal(t, started)
	ctrl := &recordingRefreshController{decision: selfupgrade.Decision{State: selfupgrade.StateReady, Candidate: refreshFixtureCandidate}}
	nextLn, _, outcome := stepBoardServeRefresh(serveRefreshInput{
		srv: &srv, ln: ln, admitted: admitted, dec: ctrl.decision,
		refresh: refreshFixtureDriverLog(ctrl, t.Logf), env: []string{"PATH=/usr/bin"}, argv: []string{"amq-board", "serve"},
		logf: t.Logf, drainTimeout: 30 * time.Millisecond,
		receiveStopped: func() { <-served },
	})
	if outcome != serveResumedOld {
		t.Fatalf("outcome = %v; no handler was released before timeout", outcome)
	}
	if nextLn == nil || nextLn.Addr().String() != address {
		t.Fatalf("resumed listener = %v, old address = %s", nextLn, address)
	}
	if len(ctrl.arms) != 0 || ctrl.replaces != 0 {
		t.Fatalf("timed out refresh called Arm/Replace: arms=%d replaces=%d", len(ctrl.arms), ctrl.replaces)
	}

	// Production keeps the completed request alive while binding a fresh
	// Serve channel and reopening keep-alive admission on the saved socket.
	served = productionServeResume(srv, nextLn)
	defer stopFixtureServe(nextLn, served)
	close(release)
	finished := readHTTPResponse(t, conn)
	if !strings.Contains(finished, "after-timeout") {
		t.Fatalf("old in-flight request did not finish: %q", finished)
	}
	resumedConn := dialAndWriteRequest(t, address, "Connection: close")
	if response := readHTTPResponse(t, resumedConn); !strings.Contains(response, "after-timeout") {
		t.Fatalf("page did not answer on same resumed address: %q", response)
	}
	_ = conn.Close()
	_ = resumedConn.Close()
}

func TestServeRefreshArmsOnceAndReturnedReplaceResumes(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := ln.Addr().String()
	admitted := newServeAdmissions()
	srv := &http.Server{Handler: admitted.wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "7")
		_, _ = io.WriteString(w, "running")
	}))}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	if body := requestAndReadBody(t, address); body != "running" {
		t.Fatalf("pre-refresh page = %q", body)
	}

	ctrl := &recordingRefreshController{replaceErr: errors.New("injected exec refusal")}
	decision := selfupgrade.Decision{State: selfupgrade.StateReady, Candidate: refreshFixtureCandidate}
	nextLn, _, outcome := stepBoardServeRefresh(serveRefreshInput{
		srv: &srv, ln: ln, admitted: admitted, dec: decision,
		refresh: refreshFixtureDriverLog(ctrl, t.Logf), env: []string{"PATH=/usr/bin"}, argv: []string{"amq-board", "serve", "--host", address},
		logf: t.Logf, drainTimeout: time.Second,
		receiveStopped: func() { <-served },
	})
	if outcome != serveResumedOld {
		t.Fatalf("returned Replace must resume, outcome=%v", outcome)
	}
	if len(ctrl.arms) != 1 || ctrl.arms[0] != refreshFixtureCandidate {
		t.Fatalf("Arm calls = %#v; want the checked candidate once", ctrl.arms)
	}
	if ctrl.replaces != 1 {
		t.Fatalf("Replace calls = %d; want one", ctrl.replaces)
	}
	if got := strings.Join(ctrl.argv, " "); got != "amq-board serve --host "+address {
		t.Fatalf("argv = %q", got)
	}
	if got := lookupEnv(ctrl.env, "PATH"); got != "/usr/bin" {
		t.Fatalf("running env not preserved: PATH=%q", got)
	}
	if got := strings.Count(strings.Join(ctrl.env, "\n"), serveRefreshEnvName+"="); got != 1 {
		t.Fatalf("hand-over FD entries = %d, want exactly one; env=%q", got, ctrl.env)
	}
	fdField := lookupEnv(ctrl.env, serveRefreshEnvName)
	if fdField == "" {
		t.Fatal("no inherited listener through Replace")
	}
	split := strings.Split(fdField, " ")
	if len(split) != 2 || split[1] != address {
		t.Fatalf("hand-over must carry one descriptor and old address; got %q", fdField)
	}
	if _, err := strconv.ParseUint(split[0], 10, 31); err != nil {
		t.Fatalf("hand-over descriptor is not one numeric fd: %q", split[0])
	}

	served = productionServeResume(srv, nextLn)
	defer stopFixtureServe(nextLn, served)
	// Two reads over one TCP connection prove the resumed server really
	// accepts keep-alive requests, rather than merely returning a listener.
	conn := dialAndWriteRequest(t, address, "")
	reader := bufio.NewReader(conn)
	if first := readKeepAliveResponse(t, reader); first != "running" {
		t.Fatalf("resumed keep-alive response = %q", first)
	}
	writeRequest(t, conn, "")
	if second := readKeepAliveResponse(t, reader); second != "running" {
		t.Fatalf("second keep-alive response = %q", second)
	}
	_ = conn.Close()
}

func TestWatchReadyDecisionArmsThenReplacesOnce(t *testing.T) {
	t.Parallel()
	clock := &fakeRefreshClock{t: time.Unix(1700000000, 0)}
	ctrl := &recordingRefreshController{decision: selfupgrade.Decision{State: selfupgrade.StateReady, Candidate: refreshFixtureCandidate}, replaceErr: errors.New("injected exec refusal")}
	d := &boardRefreshDriver{ctrl: ctrl, process: "watch", logf: func(string, ...any) {}, now: clock.now}
	d.settle(clock.t) // The first clean observation precedes readiness.
	sched := &eventScheduler{now: clock.now, refresh: d}
	sched.maybeRefresh(clock.t)
	if len(ctrl.arms) != 1 || ctrl.arms[0] != refreshFixtureCandidate {
		t.Fatalf("watch Arm calls = %#v", ctrl.arms)
	}
	if ctrl.replaces != 1 {
		t.Fatalf("watch Replace calls = %d, want one", ctrl.replaces)
	}
	// Original argv/env still flow from the real watch call site. Any FD env
	// is reserved for serve and must not be synthesized by the watch.
	if lookupEnv(ctrl.env, serveRefreshEnvName) != "" {
		t.Fatal("watch introduced a listener hand-over")
	}
}

func waitSignal(t *testing.T, wait <-chan struct{}) {
	t.Helper()
	select {
	case <-wait:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for handler admission")
	}
}

func dialAndWriteRequest(t *testing.T, address, extraHeader string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	writeRequest(t, conn, extraHeader)
	return conn
}
func writeRequest(t *testing.T, conn net.Conn, extraHeader string) {
	t.Helper()
	_, err := fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: board.test\r\n%s\r\n", requestHeaderTerm(extraHeader))
	if err != nil {
		t.Fatal(err)
	}
}
func requestHeaderTerm(extraHeader string) string {
	if extraHeader == "" {
		return ""
	}
	return extraHeader + "\r\n\r\n"
}
func readHTTPResponse(t *testing.T, conn net.Conn) string {
	t.Helper()
	data, err := io.ReadAll(bufio.NewReader(conn))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
func requestAndReadBody(t *testing.T, address string) string {
	t.Helper()
	resp, err := http.Get("http://" + address + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
func readKeepAliveResponse(t *testing.T, reader *bufio.Reader) string {
	t.Helper()
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet, ProtoMajor: 1, ProtoMinor: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.Close {
		raw, _ := io.ReadAll(reader)
		t.Logf("response remaining raw = %q", raw)
		t.Fatal("resumed response disabled keep-alive")
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func refreshFixtureDriverLog(ctrl refreshController, logf func(string, ...any)) *boardRefreshDriver {
	return &boardRefreshDriver{ctrl: ctrl, process: "serve", logf: logf, now: time.Now}
}

type completedPageWorkController struct {
	recordingRefreshController
	buildReturned <-chan struct{}
}

func (c *completedPageWorkController) Arm(candidate selfupgrade.ImageEvidence, checkedAt time.Time) error {
	select {
	case <-c.buildReturned:
		return c.recordingRefreshController.Arm(candidate, checkedAt)
	default:
		return errors.New("page work has not returned")
	}
}

func TestServeRefreshHeldPageWorkBlocksArmUntilCompletion(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	admitted := newServeAdmissions()
	srv := &http.Server{Handler: admitted.wrap(http.NotFoundHandler())}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	started := make(chan struct{})
	releaseBuild := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseBuild) }) }
	defer release()
	buildReturned := make(chan struct{})
	live := &board.Live{Ctx: context.Background(), Now: time.Now, Logf: t.Logf, Build: func(context.Context, board.FileConfig) board.Model {
		close(started)
		<-releaseBuild
		close(buildReturned)
		return board.Model{GeneratedAt: time.Now()}
	}}
	// Refresh uses the same WaitGroup that Live.Wait and the production helper
	// share, without manufacturing work unrelated to the production counter.
	live.Load = func() (board.FileConfig, []string) { return board.DefaultFileConfig(), nil }
	go live.Refresh(context.Background())
	<-started
	ctrl := &completedPageWorkController{buildReturned: buildReturned}
	ctrl.replaceErr = errors.New("injected exec refusal")
	nextLn, _, outcome := stepBoardServeRefresh(serveRefreshInput{
		srv: &srv, ln: ln, admitted: admitted,
		dec:     selfupgrade.Decision{State: selfupgrade.StateReady, Candidate: refreshFixtureCandidate},
		refresh: refreshFixtureDriverLog(ctrl, t.Logf), argv: []string{"amq-board", "serve"},
		env: []string{}, logf: t.Logf, drainTimeout: 30 * time.Second,
		receiveStopped: func() { <-served }, waitPageWork: func(left time.Duration) bool {
			release()
			return live.WaitTimeout(left)
		},
	})
	if outcome != serveResumedOld {
		t.Fatalf("returned Replace outcome = %v", outcome)
	}
	if nextLn != nil {
		_ = nextLn.Close()
	}
	if !live.WaitTimeout(5 * time.Second) {
		t.Fatal("refresh resumed without waiting for page work")
	}
	if len(ctrl.arms) != 1 || ctrl.replaces != 1 {
		t.Fatalf("completed page work did not permit one Arm/Replace: %d %d", len(ctrl.arms), ctrl.replaces)
	}
}

func TestServeRefreshPageWorkTimeoutDoesNotArm(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	admitted := newServeAdmissions()
	srv := &http.Server{Handler: admitted.wrap(http.NotFoundHandler())}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	release := make(chan struct{})
	started := make(chan struct{})
	live := &board.Live{Ctx: context.Background(), Now: time.Now, Logf: t.Logf, Build: func(context.Context, board.FileConfig) board.Model {
		close(started)
		<-release
		return board.Model{GeneratedAt: time.Now()}
	}}
	live.Load = func() (board.FileConfig, []string) { return board.DefaultFileConfig(), nil }
	go live.Refresh(context.Background())
	// CI run 50960646205: without this wait, the refresh could start after WaitTimeout had already found no work.
	<-started
	ctrl := &recordingRefreshController{}
	nextLn, _, outcome := stepBoardServeRefresh(serveRefreshInput{
		srv: &srv, ln: ln, admitted: admitted,
		dec:     selfupgrade.Decision{State: selfupgrade.StateReady, Candidate: refreshFixtureCandidate},
		refresh: refreshFixtureDriverLog(ctrl, t.Logf), argv: []string{"amq-board", "serve"},
		env: []string{}, logf: t.Logf, drainTimeout: 30 * time.Millisecond,
		receiveStopped: func() { <-served }, waitPageWork: live.WaitTimeout,
	})
	close(release)
	live.Wait()
	if nextLn != nil {
		_ = nextLn.Close()
	}
	if outcome != serveResumedOld || len(ctrl.arms) != 0 || ctrl.replaces != 0 {
		t.Fatalf("timed page work outcome=%v Arm=%d Replace=%d", outcome, len(ctrl.arms), ctrl.replaces)
	}
}
