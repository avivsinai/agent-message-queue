package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

type recordingRefreshController struct {
	decision  []selfupgrade.Decision
	calls     []string
	settle    []error
	status    selfupgrade.Status
	candidate selfupgrade.ImageEvidence
	argv      []string
	env       []string
}

func newRecordingRefreshController(decisions ...selfupgrade.Decision) *recordingRefreshController {
	return &recordingRefreshController{decision: decisions, status: selfupgrade.Status{Enabled: true, Eligible: true, State: selfupgrade.StateNone}}
}
func (r *recordingRefreshController) Check(now time.Time) selfupgrade.Decision {
	r.calls = append(r.calls, "Check @"+now.Format(time.RFC3339))
	decision := selfupgrade.Decision{State: selfupgrade.StateNone}
	if len(r.decision) != 0 {
		decision, r.decision = r.decision[0], r.decision[1:]
	}
	r.candidate = decision.Candidate
	return decision
}
func (r *recordingRefreshController) Arm(candidate selfupgrade.ImageEvidence, now time.Time) error {
	if candidate != r.candidate {
		r.calls = append(r.calls, "Arm wrong candidate")
	} else {
		r.calls = append(r.calls, "Arm @"+now.Format(time.RFC3339))
	}
	return nil
}
func (r *recordingRefreshController) Replace(now time.Time, argv, env []string) error {
	r.calls = append(r.calls, "Replace @"+now.Format(time.RFC3339))
	r.argv, r.env = append([]string(nil), argv...), append([]string(nil), env...)
	return nil
}
func (r *recordingRefreshController) Settle(time.Time) error {
	r.calls = append(r.calls, "Settle")
	if len(r.settle) != 0 {
		err := r.settle[0]
		r.settle = r.settle[1:]
		return err
	}
	return nil
}
func (r *recordingRefreshController) Status() selfupgrade.Status { return r.status }
func testSelfUpgradeDriver(ctrl refreshController) *selfUpgradeDriver {
	return &selfUpgradeDriver{ctrl: ctrl, now: func() time.Time { return time.Unix(1_700_000_000, 0).UTC() }}
}

func TestSelfUpgradeDriverReadyCallOrder(t *testing.T) {
	candidate := selfupgrade.ImageEvidence{EmbeddedVersion: "1.1.0"}
	ctrl := newRecordingRefreshController(selfupgrade.Decision{State: selfupgrade.StateReady, Candidate: candidate})
	driver := testSelfUpgradeDriver(ctrl)
	if err := driver.maintain(context.Background()); err != nil {
		t.Fatalf("maintain with no error: %v", err)
	}
	if want := []string{"Check @2023-11-14T22:13:20Z", "Arm @2023-11-14T22:13:20Z", "Replace @2023-11-14T22:13:20Z"}; !reflect.DeepEqual(ctrl.calls, want) {
		t.Fatalf("controller calls = %#v, want %#v", ctrl.calls, want)
	}
	if !reflect.DeepEqual(ctrl.argv, os.Args) || !reflect.DeepEqual(ctrl.env, os.Environ()) {
		t.Fatalf("controller did not receive process invocation: argv=%#v env=%#v", ctrl.argv, ctrl.env)
	}
}

// Issue 1022: the keepalive settings file applies on the next supervise pass
// without a restart.
func TestSelfUpgradeSettingAppliesLive(t *testing.T) {
	for _, tt := range []struct {
		name          string
		noSelfUpgrade bool
		settings      string
		wantNotice    string
		wantDisabled  bool
		wantChecks    int
	}{
		{name: "false stops a newer candidate", settings: `{"schema":1,"settings":{"self_upgrade":false}}`, wantNotice: "disabled by self_upgrade=false", wantDisabled: true},
		{name: "true after false reopens a pass", settings: `{"schema":1,"settings":{"self_upgrade":false}}`, wantNotice: "disabled by self_upgrade=false", wantDisabled: true, wantChecks: 3},
		{name: "true does not enable a supervisor started with --no-self-upgrade", noSelfUpgrade: true, settings: `{"schema":1,"settings":{"self_upgrade":true}}`, wantNotice: "stays disabled by --no-self-upgrade"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := newRecordingRefreshController(selfupgrade.Decision{State: selfupgrade.StateReady})
			driver := testSelfUpgradeDriver(ctrl)
			driver.noSelfUpgrade = tt.noSelfUpgrade
			driver.settingsPath = filepath.Join(t.TempDir(), "settings.json")
			if err := os.WriteFile(driver.settingsPath, []byte(tt.settings), 0o600); err != nil {
				t.Fatal(err)
			}
			if notice := driver.reloadSettings(); !strings.Contains(notice, tt.wantNotice) {
				t.Fatalf("reloadSettings() notice = %q, want %q", notice, tt.wantNotice)
			}
			if driver.disabledBySettings != tt.wantDisabled {
				t.Fatalf("disabledBySettings = %v, want %v", driver.disabledBySettings, tt.wantDisabled)
			}
			if tt.wantChecks > 0 {
				if err := os.WriteFile(driver.settingsPath, []byte(`{"schema":1,"settings":{"self_upgrade":true}}`), 0o600); err != nil {
					t.Fatal(err)
				}
				driver.reloadSettings()
			}
			for range 3 {
				_ = driver.maintain(context.Background())
			}
			if tt.wantChecks > 0 {
				want := []string{"Check @2023-11-14T22:13:20Z", "Arm @2023-11-14T22:13:20Z", "Replace @2023-11-14T22:13:20Z", "Check @2023-11-14T22:13:20Z", "Check @2023-11-14T22:13:20Z"}
				if !reflect.DeepEqual(ctrl.calls, want) {
					t.Fatalf("recovery controller calls = %#v, want ready handoff once then observation only", ctrl.calls)
				}
			} else if ctrl.calls != nil {
				t.Fatalf("settings gate made controller calls: %#v", ctrl.calls)
			}
		})
	}
}

// Review finding: an absent local settings file must not be mistaken for an
// explicit self_upgrade=true request requiring a startup-state notice.
func TestSelfUpgradeDriverAbsentSettingsDoesNotRequestStartupEnable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	t.Run("no-self-upgrade", func(t *testing.T) {
		driver := testSelfUpgradeDriver(newRecordingRefreshController())
		driver.noSelfUpgrade = true
		driver.settingsPath = path
		if notice := driver.reloadSettings(); notice != "" {
			t.Fatalf("absent settings notice = %q, want none", notice)
		}
	})
	t.Run("shared off after local false was deleted", func(t *testing.T) {
		ctrl := newRecordingRefreshController()
		ctrl.status = selfupgrade.Status{Eligible: false, DisabledReason: "~/.amq/self-upgrade.json"}
		driver := testSelfUpgradeDriver(ctrl)
		driver.settingsPath = path
		driver.sharedNotice = true
		driver.disabledBySettings = true
		notice := driver.reloadSettings()
		if !strings.Contains(notice, "is no longer disabled by") || strings.Contains(notice, "needs a restart to enable") {
			t.Fatalf("shared switch off with deleted local false notice = %q, want local recovery only", notice)
		}
	})
}

func TestSelfUpgradeDriverSettlesOnce(t *testing.T) {
	ctrl := newRecordingRefreshController()
	ctrl.settle = []error{errors.New("state write deferred"), nil, nil}
	driver := testSelfUpgradeDriver(ctrl)
	if err := driver.settle(); err == nil {
		t.Fatal("first settlement write returned nil")
	}
	if err := driver.settle(); err != nil {
		t.Fatalf("second settlement: %v", err)
	}
	if err := driver.settle(); err != nil {
		t.Fatalf("settle after success: %v", err)
	}
	if want := []string{"Settle", "Settle"}; !reflect.DeepEqual(ctrl.calls, want) {
		t.Fatalf("settlement calls = %#v, want two attempts only", ctrl.calls)
	}
}
