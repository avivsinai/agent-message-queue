package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

type fakeUpRefreshController struct {
	decision selfupgrade.Decision
	checks   int
	arms     int
	replaces int
	settles  int
	replace  error
}

func (f *fakeUpRefreshController) Check(time.Time) selfupgrade.Decision {
	f.checks++
	return f.decision
}

func (f *fakeUpRefreshController) Arm(selfupgrade.ImageEvidence, time.Time) error {
	f.arms++
	return nil
}

func (f *fakeUpRefreshController) Replace(time.Time, []string, []string) error {
	f.replaces++
	return f.replace
}

func (f *fakeUpRefreshController) Settle(time.Time) error {
	f.settles++
	return nil
}

func TestRunUpNoSelfUpgradeFlagReachesRealController(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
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

func TestUpRefreshCheckRateLimitHoldsAfterStopSignal(t *testing.T) {
	ctrl := &fakeUpRefreshController{decision: selfupgrade.Decision{State: selfupgrade.StateReady}, replace: errors.New("exec refused")}
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	driver := &upRefreshDriver{ctrl: ctrl, now: func() time.Time { return now }, logf: func(string, ...any) {}}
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
		{name: "same release", running: "0.1.0", installed: "0.1.0"},
		{name: "older release", running: "0.2.0", installed: "0.1.0"},
		{name: "unreadable release", running: "0.1.0", installed: "dev"},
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
