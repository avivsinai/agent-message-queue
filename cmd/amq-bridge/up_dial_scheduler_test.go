package main

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/fsnotify/fsnotify"
)

func TestUpDialerDebouncesTxAndPullsOnInterval(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var calls []time.Duration
	timeout := time.Second
	release := make(chan struct{})
	testDone := make(chan struct{})
	dials := make(chan struct{}, 4)
	scheduler := newUpDialScheduler(upDialSchedulerConfig{
		peers: []string{"linux"}, debounce: 50 * time.Millisecond,
		now: func() time.Time { return now },
		load: func(string, string) (bridge.DialConfig, error) {
			return bridge.DialConfig{Timeout: timeout, Interval: time.Minute}, nil
		},
		dial: func(_ context.Context, _ string, _ string, cfg bridge.DialConfig) error {
			mu.Lock()
			calls = append(calls, cfg.Timeout)
			mu.Unlock()
			dials <- struct{}{}
			select {
			case <-release:
			case <-testDone:
			}
			return nil
		},
	})
	defer scheduler.close()
	defer close(testDone) // runs before close(): unblock any dial it waits on
	// Drain the startup pull (pullAt is zero): every later assertion is
	// synchronous against scheduler state, not racing a goroutine.
	scheduler.tick(now)
	<-dials
	release <- struct{}{}
	waitUpDialIdle(t, scheduler, "linux")
	scheduler.txChanged("linux")
	scheduler.txChanged("linux")
	scheduler.tick(now.Add(25 * time.Millisecond))
	scheduler.mu.Lock()
	running := scheduler.peers["linux"].running
	scheduler.mu.Unlock()
	if running {
		t.Fatal("tx dial ran before the debounce elapsed")
	}
	scheduler.tick(now.Add(50 * time.Millisecond))
	scheduler.mu.Lock()
	running = scheduler.peers["linux"].running
	scheduler.mu.Unlock()
	if !running {
		t.Fatal("debounced tx did not dial")
	}
	release <- struct{}{}
	waitUpDialIdle(t, scheduler, "linux")
	<-dials // drain the debounced tx dial's completion
	timeout = 2 * time.Second
	scheduler.tick(now.Add(50*time.Millisecond + 59*time.Second))
	select {
	case <-dials:
		t.Fatal("interval pull ran early")
	default:
	}
	scheduler.tick(now.Add(50*time.Millisecond + time.Minute))
	select {
	case <-dials:
	case <-time.After(time.Second):
		t.Fatal("quiet tx did not pull on interval")
	}
	release <- struct{}{} // let the pull dial return before close waits on it
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 3 || calls[0] != time.Second || calls[1] != time.Second || calls[2] != 2*time.Second {
		t.Fatalf("dial config was not reloaded per exchange: %v", calls)
	}
}

func TestUpDialerBackoffCapsAndCloseCancelsChild(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	started := make(chan context.Context, 1)
	scheduler := newUpDialScheduler(upDialSchedulerConfig{
		peers: []string{"linux"}, now: func() time.Time { return now },
		load: func(string, string) (bridge.DialConfig, error) {
			return bridge.DialConfig{Interval: time.Second, Timeout: time.Minute}, nil
		},
		dial: func(ctx context.Context, _ string, _ string, _ bridge.DialConfig) error {
			started <- ctx
			<-ctx.Done()
			return ctx.Err()
		},
		logf: func(string, ...any) {},
	})
	scheduler.tick(now)
	ctx := <-started
	scheduler.close()
	select {
	case <-ctx.Done():
	default:
		t.Fatal("close did not cancel in-flight dial")
	}
	if !scheduler.closed || !scheduler.peers["linux"].running {
		t.Fatal("close did not preserve closed state while child exits")
	}
}

func TestUpDialerBackoffDoublesAndCaps(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	scheduler := newUpDialScheduler(upDialSchedulerConfig{
		peers: []string{"linux"}, now: func() time.Time { return now },
		load: func(string, string) (bridge.DialConfig, error) {
			return bridge.DialConfig{Interval: time.Second, Timeout: time.Minute}, nil
		},
		dial: func(context.Context, string, string, bridge.DialConfig) error { return context.DeadlineExceeded },
		logf: func(string, ...any) {},
	})
	defer scheduler.close()
	scheduler.retryDelay = func(delay time.Duration) time.Duration { return delay }
	for i, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, 64 * time.Second, 128 * time.Second, 256 * time.Second, 5 * time.Minute, 5 * time.Minute} {
		scheduler.tick(now)
		waitUpDialIdle(t, scheduler, "linux")
		if got := scheduler.peers["linux"].retryAt.Sub(now); got != want {
			t.Fatalf("iteration %d backoff = %s, want %s; now=%s next=%s recorded=%s", i, got, want, now, scheduler.peers["linux"].retryAt, scheduler.peers["linux"].backoff)
		}
		now = scheduler.peers["linux"].retryAt
	}
}

// Regression for agent-message-queue-et4l: saved-command couriers with
// waiting mail must leave a simultaneous failure at different retry times.
func TestUpDialerSavedCommandsWithWaitingMailRetryOutOfStep(t *testing.T) {
	root := t.TempDir()
	txDir := filepath.Join(root, "bridge", "tx", "linux")
	if err := os.MkdirAll(txDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("waiting"))
	id := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:]))
	if err := os.WriteFile(filepath.Join(txDir, id), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	schedulers := make([]*upDialScheduler, 2)
	for i := range schedulers {
		s := newUpDialScheduler(upDialSchedulerConfig{
			root: root, peers: []string{"linux"}, now: func() time.Time { return now },
			load: func(string, string) (bridge.DialConfig, error) {
				return bridge.DialConfig{Interval: time.Hour, Timeout: time.Second}, nil
			},
			dial: func(context.Context, string, string, bridge.DialConfig) error {
				return context.DeadlineExceeded
			},
			logf: func(string, ...any) {},
		})
		s.peers["linux"].backoff = upDialMaxBackoff
		defer s.close()
		schedulers[i] = s
	}

	separated := false
	for range 4 {
		delays := make([]time.Duration, len(schedulers))
		next := now
		for i, s := range schedulers {
			s.tick(now)
			waitUpDialIdle(t, s, "linux")
			peer := s.peers["linux"]
			delays[i] = peer.retryAt.Sub(now)
			if delays[i] < 0 || delays[i] > 15*time.Second {
				t.Errorf("scheduler %d retry delay = %s, want at most 15s", i, delays[i])
			}
			if peer.retryAt.After(next) {
				next = peer.retryAt
			}
		}
		if delays[0] != delays[1] {
			separated = true
			break
		}
		now = next
	}
	if !separated {
		t.Fatal("saved-command schedulers stayed in step for four failures")
	}
}

func TestUpSelfRefreshClosesDialBeforeReplace(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "bridge", "tx"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan context.Context, 1)
	replaced := make(chan struct{}, 1)
	previousDialer, previousWatcher := newUpDialer, newUpWatcher
	t.Cleanup(func() { newUpDialer, newUpWatcher = previousDialer, previousWatcher })
	var dialer *upDialScheduler
	newUpDialer = func(string) (*upDialScheduler, error) {
		dialer = newUpDialScheduler(upDialSchedulerConfig{peers: []string{"linux"},
			load: func(string, string) (bridge.DialConfig, error) {
				return bridge.DialConfig{Interval: time.Second, Timeout: time.Minute}, nil
			},
			dial: func(ctx context.Context, _ string, _ string, _ bridge.DialConfig) error {
				started <- ctx
				<-ctx.Done()
				return ctx.Err()
			},
		})
		return dialer, nil
	}
	newUpWatcher = func() (*upWatcher, error) {
		return &upWatcher{events: make(chan fsnotify.Event), errors: make(chan error), add: func(string) error { return nil }, close: func() error { return nil }}, nil
	}
	ctrl := &fakeUpRefreshController{decision: selfupgrade.Decision{State: selfupgrade.StateReady}}
	ctrl.onCheck = func() { dialer.tick(time.Now()) }
	ctrl.onReplace = func() {
		child := <-started
		select {
		case <-child.Done():
			replaced <- struct{}{}
		default:
			t.Error("Replace ran before dial child exited")
		}
	}
	now := time.Now()
	driver := &upRefreshDriver{ctrl: ctrl, settled: true, now: func() time.Time {
		now = now.Add(31 * time.Second)
		return now
	}, logf: func(string, ...any) {}}
	go func() {
		_, _ = watchUpPass(ctx, root, time.Hour, driver, 10*time.Millisecond, nil)
	}()
	select {
	case <-replaced:
	case <-time.After(time.Second):
		t.Fatalf("dial child was not closed before replacement: checks=%d arms=%d replaces=%d", ctrl.checks, ctrl.arms, ctrl.replaces)
	}
	if ctrl.replaces != 1 {
		t.Fatalf("replace calls = %d", ctrl.replaces)
	}
}

func waitUpDialIdle(t *testing.T, scheduler *upDialScheduler, peer string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		scheduler.mu.Lock()
		running := scheduler.peers[peer].running
		scheduler.mu.Unlock()
		if !running {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("dial did not settle")
}

func TestUpDialerTxAfterPullIsIndependentOfQuietPeer(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	dialed := make(chan string, 4)
	scheduler := newUpDialScheduler(upDialSchedulerConfig{
		peers: []string{"linux", "mac"}, now: func() time.Time { return now },
		load: func(_ string, peer string) (bridge.DialConfig, error) {
			return bridge.DialConfig{Argv: []string{"start-" + peer}, Interval: time.Hour, Timeout: time.Second}, nil
		},
		dial: func(_ context.Context, _ string, peer string, _ bridge.DialConfig) error {
			dialed <- peer
			return nil
		},
	})
	defer scheduler.close()
	scheduler.tick(now)
	for range 2 {
		<-dialed
		waitUpDialIdle(t, scheduler, "linux")
		waitUpDialIdle(t, scheduler, "mac")
	}
	scheduler.txChanged("linux")
	scheduler.tick(now.Add(500 * time.Millisecond))
	select {
	case peer := <-dialed:
		t.Fatalf("debounce violated by %s", peer)
	default:
	}
	scheduler.tick(now.Add(time.Second))
	select {
	case peer := <-dialed:
		if peer != "linux" {
			t.Fatalf("tx dialed %s, want linux", peer)
		}
	case <-time.After(time.Second):
		t.Fatal("post-pull tx waited for interval")
	}
	select {
	case peer := <-dialed:
		t.Fatalf("quiet peer %s was pulled by another peer's tx", peer)
	default:
	}
}

func TestUpDialerDialsTheRecordItReads(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	cfg := bridge.DialConfig{Argv: []string{"original"}, Path: "original-path", Interval: time.Hour, Timeout: time.Second}
	loadErr := error(nil)
	dialed := make(chan bridge.DialConfig, 3)
	scheduler := newUpDialScheduler(upDialSchedulerConfig{
		peers: []string{"linux"}, now: func() time.Time { return now },
		load: func(string, string) (bridge.DialConfig, error) { return cfg, loadErr },
		dial: func(_ context.Context, _ string, _ string, got bridge.DialConfig) error {
			dialed <- got
			return nil
		},
		logf: func(string, ...any) {},
	})
	defer scheduler.close()
	scheduler.tick(now)
	<-dialed
	waitUpDialIdle(t, scheduler, "linux")
	// The dial record is fully hot: the next attempt execs the record as it
	// reads it now — argv, path, and timing, with no restart line.
	cfg.Argv, cfg.Path = []string{"replacement"}, "replacement-path"
	cfg.Timeout, cfg.Interval = 2*time.Second, 2*time.Hour
	scheduler.txChanged("linux")
	scheduler.tick(now.Add(time.Second))
	second := <-dialed
	if second.Argv[0] != "replacement" || second.Path != "replacement-path" ||
		second.Timeout != 2*time.Second || second.Interval != 2*time.Hour {
		t.Fatalf("dial did not follow the changed record: %+v", second)
	}
	waitUpDialIdle(t, scheduler, "linux")
	// A refused read dials nothing and keeps no last-good transport.
	loadErr = errors.New("refused")
	scheduler.txChanged("linux")
	scheduler.tick(now.Add(2 * time.Second))
	select {
	case got := <-dialed:
		t.Fatalf("refused record dialed: %+v", got)
	default:
	}
}

func TestUpDialerRetryTriggersBeforePullInterval(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	attempts := 0
	dialed := make(chan struct{}, 2)
	scheduler := newUpDialScheduler(upDialSchedulerConfig{
		peers: []string{"linux"}, now: func() time.Time { return now },
		load: func(string, string) (bridge.DialConfig, error) {
			return bridge.DialConfig{Interval: time.Minute, Timeout: time.Second}, nil
		},
		dial: func(context.Context, string, string, bridge.DialConfig) error {
			attempts++
			dialed <- struct{}{}
			if attempts == 1 {
				return context.DeadlineExceeded
			}
			return nil
		},
		logf: func(string, ...any) {},
	})
	defer scheduler.close()
	scheduler.retryDelay = func(delay time.Duration) time.Duration { return delay }
	scheduler.tick(now)
	<-dialed
	waitUpDialIdle(t, scheduler, "linux")
	scheduler.tick(now.Add(time.Second))
	select {
	case <-dialed:
	case <-time.After(time.Second):
		t.Fatal("expired retry did not trigger before pull interval")
	}
	waitUpDialIdle(t, scheduler, "linux")
	if !scheduler.peers["linux"].retryAt.IsZero() {
		t.Fatal("successful retry left retry trigger armed")
	}
}

// Regression for the PR #2239 review: tick and rescan must share refusal
// state, and rescan must report recovery without suppressing the next dial.
func TestUpDialerConfigDiagnosticsFollowStateChanges(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := newBridgeRoot(t, "mac")
	host, err := xferv3.ParseHost("linux")
	if err != nil {
		t.Fatal(err)
	}
	peer, err := xferv3.NewPeer(host, nil, [32]byte{1})
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	record, err := bridge.SaveDialConfig(bridge.DialConfig{Root: root, Peer: "linux", RemoteRoot: "/srv/amq", RemoteBin: "/opt/amq/amq-bridge",
		Argv: []string{"/bin/true"}, Path: os.Getenv("PATH"), Timeout: time.Second, Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var logs []string
	dialed := make(chan struct{}, 2)
	scheduler := newUpDialScheduler(upDialSchedulerConfig{
		root: root, peers: []string{"linux"}, now: func() time.Time { return now },
		dial: func(context.Context, string, string, bridge.DialConfig) error {
			dialed <- struct{}{}
			return nil
		},
		logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
	})
	defer scheduler.close()
	scheduler.tick(now)
	<-dialed
	waitUpDialIdle(t, scheduler, "linux")

	// A refused record dials nothing. The rescan sees the same refusal and
	// stays quiet instead of logging it under a differently formatted key.
	if err := os.Chmod(record, 0o644); err != nil {
		t.Fatal(err)
	}
	scheduler.txChanged("linux")
	scheduler.tick(now.Add(time.Second))
	scheduler.rescan()
	select {
	case <-dialed:
		t.Fatal("refused record dialed")
	default:
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "refused") {
		t.Fatalf("refusal logs = %v, want one line across tick and rescan", logs)
	}

	// The rescan reports recovery and adds the readable record. Its next tick
	// dials, and a later rescan and idle tick add no lines.
	if err := os.Chmod(record, 0o600); err != nil {
		t.Fatal(err)
	}
	scheduler.rescan()
	scheduler.tick(now.Add(2 * time.Second))
	select {
	case <-dialed:
	case <-time.After(time.Second):
		t.Fatal("recovered record did not dial")
	}
	waitUpDialIdle(t, scheduler, "linux")
	scheduler.rescan()
	scheduler.tick(now.Add(3 * time.Second))
	if len(logs) != 3 || !strings.Contains(logs[1], "recovered") || !strings.Contains(logs[2], "record added") {
		t.Fatalf("config logs = %v, want refusal, recovery, then record added", logs)
	}
}

func TestUpDialerRefusedRecordSkipsPeerAndUpStarts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := newBridgeRoot(t, "mac")
	host, err := xferv3.ParseHost("linux")
	if err != nil {
		t.Fatal(err)
	}
	peer, err := xferv3.NewPeer(host, nil, [32]byte{1})
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	// A corrupt record (wrong mode) must not stop up: one log line, no dial.
	record, err := bridge.DialConfigPath(root, "linux")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(record), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	scheduler := newUpDialScheduler(upDialSchedulerConfig{root: root, logf: logf})
	defer scheduler.close()
	if got, _, _ := scheduler.configuredPeers(); len(got) != 0 {
		t.Fatalf("refused record was not skipped: names=%v", got)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "not dialing") {
		t.Fatalf("refused record logs = %v, want one skip line", logs)
	}
	if scheduler.hasPeers() {
		t.Fatal("refused record produced a dial peer")
	}
	started, err := newUpDialer(root)
	if err != nil {
		t.Fatalf("a refused dial record stopped up start: %v", err)
	}
	defer started.close()
	if started.hasPeers() {
		t.Fatal("refused record produced a dial peer at up start")
	}
	// A peer-list failure dials nothing and never returns an error: bridge/
	// peers as a plain file makes os.ReadDir fail with ENOTDIR.
	blocked := t.TempDir()
	if err := os.MkdirAll(filepath.Join(blocked, "bridge"), 0o700); err != nil {
		t.Fatal(err)
	}
	peersFile := filepath.Join(blocked, "bridge", "peers")
	if err := os.WriteFile(peersFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	logs = nil
	blockedScheduler := newUpDialScheduler(upDialSchedulerConfig{root: blocked, logf: logf})
	defer blockedScheduler.close()
	if got, _, listedOK := blockedScheduler.configuredPeers(); got != nil || listedOK {
		t.Fatalf("peer-list failure was not swallowed: names=%v", got)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "not dialing") {
		t.Fatalf("peer-list failure logs = %v", logs)
	}
}

func TestUpDialerClearStopsDialing(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	configured := true
	var logs []string
	dialed := make(chan struct{}, 2)
	scheduler := newUpDialScheduler(upDialSchedulerConfig{
		peers: []string{"linux"}, now: func() time.Time { return now },
		load: func(string, string) (bridge.DialConfig, error) {
			if !configured {
				return bridge.DialConfig{}, bridge.ErrDialNotConfigured
			}
			return bridge.DialConfig{Interval: time.Minute, Timeout: time.Second}, nil
		},
		dial: func(context.Context, string, string, bridge.DialConfig) error {
			dialed <- struct{}{}
			return nil
		},
		logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
	})
	defer scheduler.close()
	scheduler.tick(now)
	<-dialed
	waitUpDialIdle(t, scheduler, "linux")
	configured = false
	scheduler.tick(now.Add(time.Minute))
	if got := len(scheduler.peers); got != 0 {
		t.Fatalf("cleared peer stayed scheduled: peers=%d", got)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "record cleared") {
		t.Fatalf("clear logs = %v, want one record-cleared line", logs)
	}
	scheduler.txChanged("linux")
	scheduler.tick(now.Add(2 * time.Minute))
	select {
	case <-dialed:
		t.Fatal("cleared peer dialed again")
	default:
	}
}

func TestUpDialerBusyExchangeKeepsBackoffQuiet(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var logs []string
	scheduler := newUpDialScheduler(upDialSchedulerConfig{
		peers: []string{"linux"}, now: func() time.Time { return now },
		load: func(string, string) (bridge.DialConfig, error) {
			return bridge.DialConfig{Interval: time.Minute, Timeout: time.Second}, nil
		},
		dial: func(context.Context, string, string, bridge.DialConfig) error {
			return fmt.Errorf("bridge exchange busy for peer linux: %w", errExchangeBusy)
		},
		logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
	})
	defer scheduler.close()
	scheduler.retryDelay = func(delay time.Duration) time.Duration { return delay }
	scheduler.tick(now)
	waitUpDialIdle(t, scheduler, "linux")
	if got := scheduler.peers["linux"].backoff; got != 0 {
		t.Fatalf("busy exchange doubled backoff to %s", got)
	}
	if !scheduler.peers["linux"].retryAt.Equal(now.Add(scheduler.debounce)) {
		t.Fatalf("busy retryAt = %s, want one debounce", scheduler.peers["linux"].retryAt)
	}
	if len(logs) != 0 {
		t.Fatalf("busy exchange logged: %v", logs)
	}
}

func TestUpDialerFailureLogsOncePerStateChange(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	attempt := 0
	var logs []string
	scheduler := newUpDialScheduler(upDialSchedulerConfig{
		peers: []string{"linux"}, now: func() time.Time { return now },
		load: func(string, string) (bridge.DialConfig, error) {
			return bridge.DialConfig{Interval: time.Minute, Timeout: time.Second}, nil
		},
		dial: func(context.Context, string, string, bridge.DialConfig) error {
			attempt++
			if attempt <= 3 {
				return errors.New("timeout")
			}
			return errors.New("auth refused")
		},
		logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
	})
	defer scheduler.close()
	scheduler.retryDelay = func(delay time.Duration) time.Duration { return delay }
	for i := range 5 {
		scheduler.tick(now)
		waitUpDialIdle(t, scheduler, "linux")
		now = now.Add(time.Duration(i+1) * time.Second)
	}
	if len(logs) != 2 || !strings.Contains(logs[0], "timeout") || !strings.Contains(logs[1], "auth refused") {
		t.Fatalf("failure logs = %v, want one per failure kind", logs)
	}
}

func TestUpDialerRescanAddsNewRecord(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := newBridgeRoot(t, "mac")
	host, err := xferv3.ParseHost("linux")
	if err != nil {
		t.Fatal(err)
	}
	peer, err := xferv3.NewPeer(host, nil, [32]byte{1})
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var logs []string
	dialed := make(chan string, 2)
	scheduler := newUpDialScheduler(upDialSchedulerConfig{
		root: root, now: func() time.Time { return now },
		dial: func(_ context.Context, _ string, peerName string, _ bridge.DialConfig) error {
			dialed <- peerName
			return nil
		},
		logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
	})
	defer scheduler.close()
	if scheduler.hasPeers() {
		t.Fatal("no dial record produced peers")
	}
	cfg := bridge.DialConfig{Root: root, Peer: "linux", RemoteRoot: "/srv/amq", RemoteBin: "/opt/amq/amq-bridge",
		Argv: []string{"/bin/true"}, Path: os.Getenv("PATH"), Timeout: time.Second, Interval: time.Minute}
	if _, err := bridge.SaveDialConfig(cfg); err != nil {
		t.Fatal(err)
	}
	scheduler.rescan()
	scheduler.mu.Lock()
	_, added := scheduler.peers["linux"]
	scheduler.mu.Unlock()
	if !added {
		t.Fatal("rescan did not add the new dial record")
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "record added") {
		t.Fatalf("rescan logs = %v, want one added line", logs)
	}
	scheduler.tick(now)
	select {
	case peerName := <-dialed:
		if peerName != "linux" {
			t.Fatalf("rescanned dial hit %s", peerName)
		}
	case <-time.After(time.Second):
		t.Fatal("added peer never dialed")
	}
}

// A refused record is dropped, not retried on every tick: the rescan
// re-reads it every 5 s at most.
func TestUpDialerRefusedRecordDroppedFromTickPath(t *testing.T) {
	scheduler := newUpDialScheduler(upDialSchedulerConfig{
		peers: []string{"linux"},
		now:   func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) },
		load:  func(string, string) (bridge.DialConfig, error) { return bridge.DialConfig{}, errors.New("refused") },
		logf:  func(string, ...any) {},
	})
	defer scheduler.close()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var loads int32
	loader := scheduler.load
	scheduler.load = func(root, name string) (bridge.DialConfig, error) {
		atomic.AddInt32(&loads, 1)
		return loader(root, name)
	}
	for i := 0; i < 100; i++ {
		scheduler.tick(now.Add(time.Duration(i) * time.Second))
	}
	if got := atomic.LoadInt32(&loads); got != 1 {
		t.Fatalf("refused record loaded %d times in 100 ticks, want 1", got)
	}
}

func TestUpSendingExchangeDoesNotArmSecondDial(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := newBridgeRoot(t, "mac")
	host, err := xferv3.ParseHost("linux")
	if err != nil {
		t.Fatal(err)
	}
	peer, err := xferv3.NewPeer(host, nil, [32]byte{1})
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	if _, err := bridge.SaveDialConfig(bridge.DialConfig{Root: root, Peer: "linux", RemoteRoot: "/srv/amq", RemoteBin: "/opt/amq/amq-bridge",
		Argv: []string{"/bin/true"}, Path: os.Getenv("PATH"), Timeout: time.Second, Interval: time.Minute}); err != nil {
		t.Fatal(err)
	}
	previousDialer, previousWatcher := newUpDialer, newUpWatcher
	t.Cleanup(func() { newUpDialer, newUpWatcher = previousDialer, previousWatcher })
	var dialerMu sync.Mutex
	var dialer *upDialScheduler
	newUpDialer = func(string) (*upDialScheduler, error) {
		dialerMu.Lock()
		defer dialerMu.Unlock()
		dialer = newUpDialScheduler(upDialSchedulerConfig{root: root, peers: []string{"linux"},
			load: func(string, string) (bridge.DialConfig, error) {
				return bridge.DialConfig{Interval: time.Minute, Timeout: time.Second}, nil
			},
			dial: func(context.Context, string, string, bridge.DialConfig) error { return nil }})
		return dialer, nil
	}
	waitDialer := func() *upDialScheduler {
		for {
			dialerMu.Lock()
			got := dialer
			dialerMu.Unlock()
			if got != nil {
				return got
			}
			time.Sleep(time.Millisecond)
		}
	}
	events := make(chan fsnotify.Event, 4)
	newUpWatcher = func() (*upWatcher, error) {
		return &upWatcher{events: events, errors: make(chan error, 1), add: func(string) error { return nil }, close: func() error { return nil }}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = watchUpPass(ctx, root, time.Hour, nil, time.Hour, nil)
	}()
	// A transfer ID file's Create (the remote's delivery or our tx write)
	// arms the tx dial; wait for the pass to observe it.
	id := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sha256.New().Sum(nil)))
	idPath := filepath.Join(root, "bridge", "tx", "linux", id)
	events <- fsnotify.Event{Name: idPath, Op: fsnotify.Create}
	scheduler := waitDialer()
	deadline := time.Now().Add(time.Second)
	for {
		scheduler.mu.Lock()
		armed := !scheduler.peers["linux"].txAt.IsZero()
		scheduler.mu.Unlock()
		if armed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("transfer file did not arm the tx dial")
		}
		time.Sleep(time.Millisecond)
	}
	// The armed dial runs and settles; the record stays, so the interval
	// pull would dial again only after a minute. Wait for the dial to
	// actually start (pullAt is stamped at start) before waiting for it
	// to settle: running is false before the start tick too.
	deadline = time.Now().Add(time.Second)
	for {
		scheduler.mu.Lock()
		started := !scheduler.peers["linux"].pullAt.IsZero()
		scheduler.mu.Unlock()
		if started {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("armed dial never started")
		}
		time.Sleep(time.Millisecond)
	}
	waitUpDialIdle(t, scheduler, "linux")
	// A sending exchange writes its transfer file through a tmp rename.
	// That is this host's own exchange output: it must not arm a second
	// dial. Without the Create|Write filter the rename re-arms and the
	// next tick dials a second time.
	events <- fsnotify.Event{Name: idPath, Op: fsnotify.Rename}
	time.Sleep(100 * time.Millisecond)
	scheduler.mu.Lock()
	rearmed := !scheduler.peers["linux"].txAt.IsZero() || scheduler.peers["linux"].running
	scheduler.mu.Unlock()
	if rearmed {
		t.Fatal("own exchange output armed a second dial")
	}
	cancel()
	<-done
}

func TestUpDialTickerHookFollowsRecordExistence(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := newBridgeRoot(t, "mac")
	host, err := xferv3.ParseHost("linux")
	if err != nil {
		t.Fatal(err)
	}
	peer, err := xferv3.NewPeer(host, nil, [32]byte{1})
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var changes []bool
	scheduler := newUpDialScheduler(upDialSchedulerConfig{root: root,
		now:            func() time.Time { return now },
		onPeersChanged: func(hasPeers bool) { changes = append(changes, hasPeers) },
		logf:           func(string, ...any) {}})
	defer scheduler.close()
	if scheduler.hasPeers() {
		t.Fatal("no dial record produced peers")
	}
	// The record arrives while up runs; the rescan hot-adds it and reports
	// the transition so the dial tick starts.
	cfg := bridge.DialConfig{Root: root, Peer: "linux", RemoteRoot: "/srv/amq", RemoteBin: "/opt/amq/amq-bridge",
		Argv: []string{"/bin/true"}, Path: os.Getenv("PATH"), Timeout: time.Second, Interval: time.Minute}
	if _, err := bridge.SaveDialConfig(cfg); err != nil {
		t.Fatal(err)
	}
	scheduler.rescan()
	if len(changes) != 1 || !changes[0] {
		t.Fatalf("hot add did not report the first record: %v", changes)
	}
	// Clearing the record stops the tick again.
	if err := bridge.ClearDialConfig(root, "linux"); err != nil {
		t.Fatal(err)
	}
	scheduler.tick(now.Add(time.Minute))
	if len(changes) != 2 || changes[1] {
		t.Fatalf("clear transitions = %v, want one false", changes)
	}
}

func TestReviewRecordReaddedBetweenPulls(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := newBridgeRoot(t, "mac")
	host, err := xferv3.ParseHost("linux")
	if err != nil {
		t.Fatal(err)
	}
	peer, err := xferv3.NewPeer(host, nil, [32]byte{1})
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	_, err = bridge.SaveDialConfig(bridge.DialConfig{Root: root, Peer: "linux", RemoteRoot: "/srv/amq", RemoteBin: "/opt/amq/amq-bridge",
		Argv: []string{"/bin/true"}, Path: os.Getenv("PATH"), Timeout: time.Second, Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var logs []string
	dialed := make(chan struct{}, 2)
	scheduler := newUpDialScheduler(upDialSchedulerConfig{
		root: root, peers: []string{"linux"}, now: func() time.Time { return now },
		dial: func(context.Context, string, string, bridge.DialConfig) error {
			dialed <- struct{}{}
			return nil
		},
		logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
	})
	defer scheduler.close()
	scheduler.tick(now)
	<-dialed
	waitUpDialIdle(t, scheduler, "linux")

	cfg, err := bridge.LoadDialConfig(root, "linux")
	if err != nil {
		t.Fatal(err)
	}
	if err := bridge.ClearDialConfig(root, "linux"); err != nil {
		t.Fatal(err)
	}
	scheduler.rescan()
	if scheduler.hasPeers() {
		t.Fatal("confirmed removal kept the fast ticker armed")
	}
	if _, err := bridge.SaveDialConfig(cfg); err != nil {
		t.Fatal(err)
	}
	scheduler.rescan()
	scheduler.tick(now.Add(11 * time.Second))
	select {
	case <-dialed:
	case <-time.After(time.Second):
		t.Fatalf("re-added record missed the next tick; logs=%v", logs)
	}
	waitUpDialIdle(t, scheduler, "linux")
	if len(logs) != 2 || !strings.Contains(logs[0], "record removed") || !strings.Contains(logs[1], "record added") {
		t.Fatalf("rescan transition logs = %v, want removal then addition", logs)
	}
}

func TestReviewUnreadableListRetainsSchedule(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := newBridgeRoot(t, "mac")
	host, err := xferv3.ParseHost("linux")
	if err != nil {
		t.Fatal(err)
	}
	peer, err := xferv3.NewPeer(host, nil, [32]byte{1})
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	_, err = bridge.SaveDialConfig(bridge.DialConfig{Root: root, Peer: "linux", RemoteRoot: "/srv/amq", RemoteBin: "/opt/amq/amq-bridge",
		Argv: []string{"/bin/true"}, Path: os.Getenv("PATH"), Timeout: time.Second, Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var logs []string
	dialed := make(chan struct{}, 2)
	scheduler := newUpDialScheduler(upDialSchedulerConfig{
		root: root, peers: []string{"linux"}, now: func() time.Time { return now },
		dial: func(context.Context, string, string, bridge.DialConfig) error {
			dialed <- struct{}{}
			return nil
		},
		logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
	})
	defer scheduler.close()
	scheduler.tick(now)
	<-dialed
	waitUpDialIdle(t, scheduler, "linux")

	if err := os.Chmod(filepath.Join(root, "bridge", "peers"), 0); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(filepath.Join(root, "bridge", "peers"), 0o700) }()
	scheduler.rescan()
	if !scheduler.hasPeers() {
		t.Fatalf("listing error erased the schedule: %v", logs)
	}
	for _, line := range logs {
		if strings.Contains(line, "record removed") {
			t.Fatalf("unreadable listing reported removal: %v", logs)
		}
	}
}

func TestUpDialPeerNameOnlyTransferFiles(t *testing.T) {
	root := string(filepath.Separator) + filepath.Join("srv", "amq")
	tx := filepath.Join(root, "bridge", "tx")
	id := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sha256.New().Sum(nil)))
	cases := []struct {
		path string
		want string
	}{
		{filepath.Join(tx, "linux", id), "linux"},
		{filepath.Join(tx, "linux", id+".no"), ""},
		{filepath.Join(tx, "linux", id+".tmp"), ""},
		{filepath.Join(tx, "linux", "notes.txt"), ""},
		{filepath.Join(tx, "linux"), ""},
		{filepath.Join(root, "elsewhere", id), ""},
	}
	for _, tc := range cases {
		if got := upDialPeerName(tc.path, root); got != tc.want {
			t.Errorf("upDialPeerName(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}
