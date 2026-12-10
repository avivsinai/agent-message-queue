package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/fsnotify/fsnotify"
)

func TestUpDialerDebouncesTxAndPullsOnInterval(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var calls []time.Duration
	timeout := time.Second
	dials := make(chan struct{}, 2)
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
			return nil
		},
	})
	defer scheduler.close()
	scheduler.txChanged("linux")
	scheduler.txChanged("linux")
	scheduler.tick(now.Add(25 * time.Millisecond))
	select {
	case <-dials:
		t.Fatal("dial ran before tx debounce")
	default:
	}
	scheduler.tick(now.Add(50 * time.Millisecond))
	select {
	case <-dials:
	case <-time.After(time.Second):
		t.Fatal("debounced tx did not dial")
	}
	waitUpDialIdle(t, scheduler, "linux")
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
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 || calls[0] != time.Second || calls[1] != 2*time.Second {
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
	for i, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, 64 * time.Second, 128 * time.Second, 256 * time.Second, 5 * time.Minute, 5 * time.Minute} {
		scheduler.tick(now)
		waitUpDialIdle(t, scheduler, "linux")
		if got := scheduler.peers["linux"].retryAt.Sub(now); got != want {
			t.Fatalf("iteration %d backoff = %s, want %s; now=%s next=%s recorded=%s", i, got, want, now, scheduler.peers["linux"].retryAt, scheduler.peers["linux"].backoff)
		}
		now = scheduler.peers["linux"].retryAt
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
		_, _ = watchUpPass(ctx, root, time.Hour, driver, 10*time.Millisecond)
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

func TestUpDialerPinsTransportAndReloadsOnlyTiming(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	cfg := bridge.DialConfig{Argv: []string{"original"}, Path: "original-path", Interval: time.Hour, Timeout: time.Second}
	loadErr := error(nil)
	dialed := make(chan bridge.DialConfig, 2)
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
	first := <-dialed
	waitUpDialIdle(t, scheduler, "linux")
	cfg.Argv, cfg.Path = []string{"replacement"}, "replacement-path"
	cfg.Timeout, cfg.Interval = 2*time.Second, 2*time.Hour
	scheduler.txChanged("linux")
	scheduler.tick(now.Add(time.Second))
	second := <-dialed
	if first.Argv[0] != "original" || second.Argv[0] != "original" || second.Path != "original-path" {
		t.Fatalf("transport identity changed: first=%+v second=%+v", first, second)
	}
	if second.Timeout != 2*time.Second || second.Interval != 2*time.Hour {
		t.Fatalf("timing was not reloaded: %+v", second)
	}
	waitUpDialIdle(t, scheduler, "linux")
	loadErr = errors.New("refused")
	scheduler.txChanged("linux")
	scheduler.tick(now.Add(2 * time.Second))
	third := <-dialed
	if third.Timeout != 2*time.Second || third.Interval != 2*time.Hour || third.Argv[0] != "original" {
		t.Fatalf("refused edit did not retain last good config: %+v", third)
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

func TestUpDialerConfigDiagnosticsFollowStateChanges(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	bad := false
	var logs []string
	dialed := make(chan struct{}, 3)
	scheduler := newUpDialScheduler(upDialSchedulerConfig{
		peers: []string{"linux"}, now: func() time.Time { return now },
		load: func(string, string) (bridge.DialConfig, error) {
			if bad {
				return bridge.DialConfig{}, errors.New("refused")
			}
			return bridge.DialConfig{Interval: time.Hour, Timeout: time.Second}, nil
		},
		dial: func(context.Context, string, string, bridge.DialConfig) error {
			dialed <- struct{}{}
			return nil
		},
		logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
	})
	defer scheduler.close()
	bad = true
	for i := range 3 {
		if i == 2 {
			bad = false
		}
		scheduler.txChanged("linux")
		scheduler.tick(now.Add(time.Duration(i+1) * time.Second))
		<-dialed
		waitUpDialIdle(t, scheduler, "linux")
	}
	if len(logs) != 2 || !strings.Contains(logs[0], "refused") || !strings.Contains(logs[1], "recovered") {
		t.Fatalf("config logs = %v, want refusal then recovery only", logs)
	}
}
