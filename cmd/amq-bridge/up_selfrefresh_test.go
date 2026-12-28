package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/fsnotify/fsnotify"
)

type fakeUpRefreshController struct {
	decision  selfupgrade.Decision
	checks    int
	arms      int
	replaces  int
	settles   int
	replace   error
	settleErr []error
	onCheck   func()
	onReplace func()
}

func (f *fakeUpRefreshController) Check(time.Time) selfupgrade.Decision {
	f.checks++
	if f.onCheck != nil {
		f.onCheck()
	}
	return f.decision
}

func (f *fakeUpRefreshController) Arm(selfupgrade.ImageEvidence, time.Time) error {
	f.arms++
	return nil
}

func (f *fakeUpRefreshController) Replace(time.Time, []string, []string) error {
	f.replaces++
	if f.onReplace != nil {
		f.onReplace()
	}
	return f.replace
}

func (f *fakeUpRefreshController) Settle(time.Time) error {
	f.settles++
	if len(f.settleErr) != 0 {
		err := f.settleErr[0]
		f.settleErr = f.settleErr[1:]
		return err
	}
	return nil
}

func TestRunUpNoSelfUpgradeFlagReachesRealController(t *testing.T) {
	t.Setenv(selfupgrade.EnvNoSelfUpgrade, "")
	previous := startUpWatch
	previousStore := startUpFromStore
	startUpFromStore = func(string) error { return nil }
	t.Cleanup(func() {
		startUpWatch = previous
		startUpFromStore = previousStore
	})
	startUpWatch = func(_ context.Context, _ string, _ time.Duration, refresh upRefresher) error {
		driver, ok := refresh.(*upRefreshDriver)
		if !ok {
			t.Fatalf("refresh = %T, want the production driver", refresh)
		}
		ctrl, ok := driver.ctrl.(*selfupgrade.Controller)
		if !ok {
			t.Fatalf("controller = %T, want the real Controller", driver.ctrl)
		}
		if status := ctrl.Status(); status.Enabled || status.DisabledReason != "--no-self-upgrade" {
			t.Fatalf("status = %+v, want parsed flag disable", status)
		}
		return nil
	}
	if err := runUp([]string{"--root", t.TempDir(), "--no-self-upgrade"}); err != nil {
		t.Fatal(err)
	}
}

func TestUpRefreshSettlesAfterCleanPass(t *testing.T) {
	driver := &upRefreshDriver{ctrl: &fakeUpRefreshController{}, now: time.Now, logf: func(string, ...any) {}}
	if err := driver.settle(); err != nil {
		t.Fatal(err)
	}
}

func TestUpRefreshReturnedReplaceKeepsSameController(t *testing.T) {
	ctrl := &fakeUpRefreshController{decision: selfupgrade.Decision{State: selfupgrade.StateReady}, replace: errors.New("exec refused")}
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	logs := []string{}
	driver := &upRefreshDriver{ctrl: ctrl, now: func() time.Time { return now }, logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }}
	if err := driver.settle(); err != nil {
		t.Fatal(err)
	}
	replace, err := driver.armReady()
	if err != nil || replace == nil {
		t.Fatalf("armReady = %v, %v, want replacement boundary", replace != nil, err)
	}
	replace()
	if ctrl.arms != 1 || ctrl.replaces != 1 {
		t.Fatalf("arms/replaces = %d/%d, want one", ctrl.arms, ctrl.replaces)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "continuing on the current image") {
		t.Fatalf("returned replacement logs = %v, want one old-image line", logs)
	}
	now = now.Add(time.Minute)
	replace, err = driver.armReady()
	if err != nil || replace == nil {
		t.Fatalf("second armReady = %v, %v, want ready", replace != nil, err)
	}
	if ctrl.arms != 2 {
		t.Fatalf("arms after ready decision = %d, want 2", ctrl.arms)
	}
}

func TestUpUnhealthyCollectedReportStillSettles(t *testing.T) {
	ctrl := &fakeUpRefreshController{settleErr: []error{errors.New("record refused")}}
	driver := &upRefreshDriver{ctrl: ctrl, now: time.Now}
	report := xferv3.Report{Unhealthy: true}
	statusErr := errors.New("xferv3: status is unhealthy")
	if err := settleStatusReport(report, statusErr, driver); err == nil || !strings.Contains(err.Error(), "record refused") {
		t.Fatalf("unhealthy collected pass didn't attempt settlement: %v", err)
	}
	if err := settleStatusReport(report, statusErr, driver); err != nil {
		t.Fatalf("business status changed watch-loop stderr behavior: %v", err)
	}
	if ctrl.settles != 2 {
		t.Fatalf("settles = %d, want retry of failed clean-pass settle", ctrl.settles)
	}
}

func TestUpSettlementDoesNotSkipUnhealthyCollectedStatus(t *testing.T) {
	root := t.TempDir()
	previousCollect := collectUpStatus
	collectUpStatus = func(gotRoot string) (xferv3.Report, error) {
		if gotRoot != root {
			t.Fatalf("status root = %q, want %q", gotRoot, root)
		}
		return xferv3.Report{Unhealthy: true}, nil
	}
	t.Cleanup(func() { collectUpStatus = previousCollect })
	ctrl := &fakeUpRefreshController{settleErr: []error{errors.New("record refused")}}
	driver := &upRefreshDriver{ctrl: ctrl, now: time.Now}
	if err := settleStatusTick(root, driver); err == nil || !strings.Contains(err.Error(), "record refused") {
		t.Fatalf("unhealthy collected report did not attempt settle: %v", err)
	}
	if err := settleStatusTick(root, driver); err != nil {
		t.Fatalf("unhealthy collected report changed the watch-loop error path: %v", err)
	}
	if ctrl.settles != 2 || !driver.settled {
		t.Fatalf("settles=%d settled=%v, want one failure then one clean-pass retry", ctrl.settles, driver.settled)
	}
}

func TestUpIdleRefreshTickerChecksWithoutStatusTick(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "bridge", "tx"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	ctrl := &fakeUpRefreshController{}
	ctrl.onCheck = func() {
		if ctrl.checks == 2 {
			cancel()
		}
	}
	now := time.Now()
	driver := &upRefreshDriver{ctrl: ctrl, settled: true, now: func() time.Time {
		now = now.Add(31 * time.Second)
		return now
	}, logf: func(string, ...any) {}}
	originalFactory := newUpWatcher
	newUpWatcher = func() (*upWatcher, error) {
		return &upWatcher{events: make(chan fsnotify.Event), errors: make(chan error), add: func(string) error { return nil }, close: func() error { return nil }}, nil
	}
	t.Cleanup(func() { newUpWatcher = originalFactory })
	replaced, err := watchUpPass(ctx, root, time.Hour, driver, time.Millisecond, nil)
	if err != nil || replaced || ctrl.checks != 2 {
		t.Fatalf("idle self-refresh = %v, %v, checks=%d; want periodic Check on its own timer", replaced, err, ctrl.checks)
	}
}

func TestUpIdleRefreshNeverChecksAfterCancel(t *testing.T) {
	originalFactory := newUpWatcher
	newUpWatcher = func() (*upWatcher, error) {
		return &upWatcher{events: make(chan fsnotify.Event), errors: make(chan error), add: func(string) error { return nil }, close: func() error { return nil }}, nil
	}
	t.Cleanup(func() { newUpWatcher = originalFactory })
	// Regression for the macOS CI select race: many rounds make a ready
	// refresh tick and cancellation repeatedly race at the same select.
	// The watcher is a no-op fake and the dialer only reads this tree;
	// recreating directories after watchUpPass creates them adds no race coverage.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "bridge", "tx"), 0o700); err != nil {
		t.Fatal(err)
	}
	for round := range 200 {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		ctrl := &fakeUpRefreshController{}
		ctrl.onCheck = func() {
			if ctrl.checks == 1 {
				cancel()
				// Keep this Check in flight until the next tick is also ready.
				time.Sleep(5 * time.Millisecond)
			}
		}
		now := time.Now()
		driver := &upRefreshDriver{ctrl: ctrl, settled: true, now: func() time.Time {
			now = now.Add(31 * time.Second)
			return now
		}, logf: func(string, ...any) {}}
		replaced, err := watchUpPass(ctx, root, time.Hour, driver, time.Millisecond, nil)
		cancel()
		if err != nil || replaced || ctrl.checks != 1 {
			t.Fatalf("round %d: replaced=%v err=%v checks=%d; want no Check after cancel", round, replaced, err, ctrl.checks)
		}
	}
}

func TestUpRefreshRetriesSettleBeforeCheckOrArm(t *testing.T) {
	ctrl := &fakeUpRefreshController{decision: selfupgrade.Decision{State: selfupgrade.StateReady}, settleErr: []error{errors.New("record failed")}}
	driver := &upRefreshDriver{ctrl: ctrl, now: time.Now, logf: func(string, ...any) {}}
	if err := driver.settle(); err == nil {
		t.Fatal("first settle succeeded; want retryable failure")
	}
	replace, err := driver.armReady()
	if err != nil || replace != nil || ctrl.checks != 0 || ctrl.arms != 0 {
		t.Fatalf("unsettled driver progressed: %v, %v, checks=%d arms=%d", replace != nil, err, ctrl.checks, ctrl.arms)
	}
	if err := driver.settle(); err != nil {
		t.Fatal(err)
	}
	if err := driver.settle(); err != nil {
		t.Fatal(err)
	}
	if ctrl.settles != 2 {
		t.Fatalf("settles = %d, want failed initial and one retry only", ctrl.settles)
	}
	replace, err = driver.armReady()
	if err != nil || replace == nil || ctrl.checks != 1 || ctrl.arms != 1 {
		t.Fatalf("settled READY driver = %v, %v, checks=%d arms=%d", replace != nil, err, ctrl.checks, ctrl.arms)
	}
}

func TestUpRefreshCheckRateLimitHoldsAfterStopSignal(t *testing.T) {
	ctrl := &fakeUpRefreshController{decision: selfupgrade.Decision{State: selfupgrade.StateReady}, replace: errors.New("exec refused")}
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	driver := &upRefreshDriver{ctrl: ctrl, now: func() time.Time { return now }, logf: func(string, ...any) {}}
	if err := driver.settle(); err != nil {
		t.Fatal(err)
	}
	replace, err := driver.armReady()
	if err != nil || replace == nil {
		t.Fatal("expected ready replacement")
	}
	now = now.Add(time.Second)
	replace, err = driver.armReady()
	if err != nil || replace != nil || ctrl.checks != 1 {
		t.Fatalf("armReady = %v, %v, checks=%d; want rate limit", replace != nil, err, ctrl.checks)
	}
}

func TestUpRefreshDisabledDecisionNeverArmsOrReplaces(t *testing.T) {
	driver := &upRefreshDriver{ctrl: &fakeUpRefreshController{decision: selfupgrade.Decision{State: selfupgrade.StateDisabled}}, now: time.Now, logf: func(string, ...any) {}}
	if err := driver.settle(); err != nil {
		t.Fatal(err)
	}
	replace, err := driver.armReady()
	if err != nil || replace != nil {
		t.Fatalf("armReady = %v, %v; want no replacement while disabled", replace != nil, err)
	}
}

func TestUpRefreshStatusNamesRunningInstalledAndRestart(t *testing.T) {
	for _, tc := range []struct {
		name, running, installed, want string
	}{
		{name: "newer and off", running: "0.1.0", installed: "0.2.0", want: "up pid 1234 runs amq-bridge 0.1.0; installed is 0.2.0; self-refresh is off (~/.amq/self-upgrade.json); restart amq-bridge up to move to 0.2.0"},
		{name: "same release", running: "0.1.0", installed: "0.1.0", want: "up pid 1234 runs amq-bridge 0.1.0"},
		{name: "older release", running: "0.2.0", installed: "0.1.0", want: "up pid 1234 runs amq-bridge 0.2.0"},
		{name: "unreadable release", running: "0.1.0", installed: "dev", want: "up pid 1234 runs amq-bridge 0.1.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := &upRefreshStatus{pid: 1234, running: tc.running, installed: tc.installed, disabled: "~/.amq/self-upgrade.json"}
			line := status.line("amq-bridge")
			if line != tc.want {
				t.Fatalf("status = %q\nwant   = %q", line, tc.want)
			}
			if strings.Contains(line, "launchctl") {
				t.Fatal("status delegated restart to a service manager")
			}
		})
	}
}

func TestUpRefreshStatusAcceptsOldPIDOnlyFile(t *testing.T) {
	status := &upRefreshStatus{predates: true, pid: 1234}
	want := "up pid 1234 predates self-refresh; restart amq-bridge up once"
	if line := status.line("amq-bridge"); line != want {
		t.Fatalf("status = %q, want %q", line, want)
	}
}

// Review found that self-upgrade renewed the waiver after the bridge lost its acknowledgement.
func TestUpRefreshDoesNotRenewEmptyLedgerWaiver(t *testing.T) {
	root := t.TempDir()
	inbox := filepath.Join(root, "agents", "receiver", "inbox", "new")
	if err := os.MkdirAll(inbox, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inbox, "mail.md"), []byte("mail"), 0o600); err != nil {
		t.Fatal(err)
	}

	args, watch, store := os.Args, startUpWatch, startUpFromStore
	t.Cleanup(func() { os.Args, startUpWatch, startUpFromStore = args, watch, store })
	os.Args = []string{"amq-bridge", "up", "--root", root, "--acknowledge-empty-ledger"}
	startUpFromStore = func(string) error { return nil }
	var replacement []string
	startUpWatch = func(_ context.Context, _ string, _ time.Duration, refresh upRefresher) error {
		replacement = refresh.(*upRefreshDriver).argv
		return nil
	}
	if err := runUp(os.Args[2:]); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "bridge", "empty-ledger.ack")); err != nil {
		t.Fatal(err)
	}
	os.Args = replacement
	if err := runUp(os.Args[2:]); !errors.Is(err, xferv3.ErrEmptyLedger) {
		t.Fatalf("replacement %q returned %v, want ErrEmptyLedger", os.Args, err)
	}
}
