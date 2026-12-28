//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/fsnotify/fsnotify"
)

type upTestRefresher struct {
	events   *[]string
	arms     int
	settles  int
	stopped  func()
	replaced bool
}

func (f *upTestRefresher) settle() error {
	f.settles++
	*f.events = append(*f.events, "settle")
	if f.settles == 4 && f.stopped != nil {
		f.stopped()
	}
	return nil
}
func (f *upTestRefresher) armReady() (func(), error) {
	if f.replaced {
		return nil, nil
	}
	f.arms++
	*f.events = append(*f.events, "arm")
	return func() {
		*f.events = append(*f.events, "replace")
		f.replaced = true
	}, nil
}

func TestWatchUpReturnedReplaceReopensWatcherWithSameDriver(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events := []string{}
	refresh := &upTestRefresher{events: &events, stopped: cancel}
	previous := newUpWatcher
	watchers := []*upWatcher{}
	closed := []bool{}
	newUpWatcher = func() (*upWatcher, error) {
		events := make(chan fsnotify.Event, 1)
		events <- fsnotify.Event{Op: fsnotify.Write}
		index := len(watchers)
		closed = append(closed, false)
		watcher := &upWatcher{events: events, errors: make(chan error), add: func(string) error { return nil }, close: func() error { closed[index] = true; return nil }}
		watchers = append(watchers, watcher)
		return watcher, nil
	}
	t.Cleanup(func() { newUpWatcher = previous })
	if err := watchUpLoop(ctx, root, time.Hour, refresh); err != nil {
		t.Fatal(err)
	}
	if len(watchers) != 2 || !closed[0] || !closed[1] {
		t.Fatalf("watchers/closes = %d/%v; both passes must close watchers", len(watchers), closed)
	}
	if !refresh.replaced || refresh.arms != 1 || refresh.settles != 4 {
		t.Fatalf("arms/settles/replaced = %d/%d/%v, want one arm/two setup-and-clean passes", refresh.arms, refresh.settles, refresh.replaced)
	}
	want := []string{"settle", "settle", "arm", "replace", "settle", "settle"}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("lifecycle = %v, want initial and clean-pass settles with retained driver", events)
	}
}

func TestUpIdleRefreshRetriesSettleWithoutAnotherStatusTick(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	collects := 0
	previousCollect := collectUpStatus
	collectUpStatus = func(string) (xferv3.Report, error) {
		collects++
		return xferv3.Report{}, nil
	}
	t.Cleanup(func() { collectUpStatus = previousCollect })
	ctrl := &fakeUpRefreshController{decision: selfupgrade.Decision{State: selfupgrade.StateReady}, settleErr: []error{errors.New("record refused")}}
	driver := &upRefreshDriver{ctrl: ctrl, now: time.Now, logf: func(string, ...any) {}}
	ctrl.onCheck = func() {
		if !driver.settled {
			t.Error("idle refresh checked before its failed initial settle was retried")
		}
		cancel()
	}
	previousWatcher := newUpWatcher
	newUpWatcher = func() (*upWatcher, error) {
		return &upWatcher{events: make(chan fsnotify.Event), errors: make(chan error), add: func(string) error { return nil }, close: func() error { return nil }}, nil
	}
	t.Cleanup(func() { newUpWatcher = previousWatcher })
	_, err := watchUpPass(ctx, root, time.Hour, driver, time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ctrl.settles != 2 || ctrl.checks != 1 || !driver.settled || collects != 1 {
		t.Fatalf("settles/checks/settled/status collections = %d/%d/%v/%d, want one collected status and idle retry before Check", ctrl.settles, ctrl.checks, driver.settled, collects)
	}
}

func TestUpPidStatusReadsHeldFileAndPredatesMissingVersionLine(t *testing.T) {
	root := t.TempDir()
	t.Setenv(selfupgrade.EnvNoSelfUpgrade, "")
	previousInstalled := readInstalledUpVersion
	previousDisabled := readUpDisabledSource
	readInstalledUpVersion = func() string { return "0.100.0" }
	readUpDisabledSource = func(string) string { return "~/.amq/self-upgrade.json" }
	t.Cleanup(func() {
		readInstalledUpVersion = previousInstalled
		readUpDisabledSource = previousDisabled
	})
	if err := xferv3.HoldPID(root, "0.99.0", func() error {
		status := readUpRefreshStatus(root)
		want := "up pid " + strconv.Itoa(os.Getpid()) + " runs amq-bridge 0.99.0; installed is 0.100.0; self-refresh is off (~/.amq/self-upgrade.json); restart amq-bridge up to move to 0.100.0"
		if line := status.line("amq-bridge"); line != want {
			t.Fatalf("status = %q\nwant = %q", line, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if status := readUpRefreshStatus(root); status != nil {
		t.Fatalf("stale unlocked pid status = %+v, want no advice", status)
	}
	legacy := t.TempDir()
	if err := os.MkdirAll(filepath.Join(legacy, "bridge"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "bridge", "up.pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(legacy, "bridge", "up.pid"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	locked, err := lock.TryLock(file)
	if err != nil || !locked {
		t.Fatalf("hold legacy pid lock = %v, %v", locked, err)
	}
	status := readUpRefreshStatus(legacy)
	want := "up pid " + strconv.Itoa(os.Getpid()) + " predates self-refresh; restart amq-bridge up once"
	if line := status.line("amq-bridge"); line != want {
		t.Fatalf("legacy status = %q, want %q", line, want)
	}
	if err := file.Truncate(0); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(strconv.Itoa(os.Getpid()) + "\nversion=\n"); err != nil {
		t.Fatal(err)
	}
	if status := readUpRefreshStatus(legacy); status != nil {
		t.Fatalf("empty version must not be read as a legacy pidfile: %+v", status)
	}
}
