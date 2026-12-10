package main

import (
	"context"
	"os"
	"path/filepath"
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
	scheduler.txChanged()
	scheduler.txChanged()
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
		if got := scheduler.peers["linux"].next.Sub(now); got != want {
			t.Fatalf("iteration %d backoff = %s, want %s; now=%s next=%s recorded=%s", i, got, want, now, scheduler.peers["linux"].next, scheduler.peers["linux"].backoff)
		}
		now = scheduler.peers["linux"].next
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

func TestRunDialExchangeContextCancellationKillsTransport(t *testing.T) {
	root := t.TempDir()
	transport := filepath.Join(root, "transport")
	if err := os.WriteFile(transport, []byte("#!/bin/sh\nsleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runDialExchangeContext(ctx, root, "linux", bridge.DialConfig{
			Argv: []string{transport}, Path: os.Getenv("PATH"), RemoteRoot: root,
			RemoteBin: "/missing/amq-bridge", Timeout: time.Minute,
		})
	}()
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled dial returned success")
		}
	case <-time.After(time.Second):
		t.Fatal("dial child outlived context cancellation")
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
