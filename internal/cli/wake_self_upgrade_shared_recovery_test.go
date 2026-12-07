//go:build darwin || linux

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

func TestSharedSwitchRecoveryClearsWakeDiagnosticWithUnchangedProbe(t *testing.T) {
	fixture := newWakeRestartFixture(t)
	removeWakeRestartRecordForTest(t, fixture)
	state := selfUpgradeStateForUnchangedLocator(t)
	state.startupEnabled = state.Enabled
	state.killSwitch = selfupgrade.NewKillSwitch(false, nil)
	cfg := wakeConfig{
		root: fixture.root, me: fixture.agent, selfUpgrade: state,
		settings:                  defaultWakeSettings(),
		inspectTerminalGeneration: func() wakeLockInspection { return fixture.lock },
	}
	start := wakeStart{selfUpgrade: state, activeAgentDir: fixture.agentDir, currentWake: fixture.lock}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(selfupgrade.EnvNoSelfUpgrade, "")
	path := filepath.Join(home, ".amq", "self-upgrade.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schema":1,"settings":{"self_upgrade":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	start.recordStartupSelfUpgrade(&cfg)
	if !cfg.selfUpgrade.disabledByShared {
		t.Fatal("startup did not carry the shared veto into the wake loop")
	}
	maintain := func() {
		t.Helper()
		if err := maintainWakeSelfUpgradeAtLoopBoundary(&cfg, fixture.agentDir, fixedWakeAdmissionWatcher{errors: make(chan error)}, false, false); err != nil {
			t.Fatal(err)
		}
		var diagnostic wakeSelfUpgradeDiagnostic
		if err := fixture.agentDir.withFD(func(dirfd int) error {
			record, exists := readWakeSelfUpgradeDiagnosticAt(dirfd, fixture.agentDir, fixture.lock)
			if !exists {
				return fmt.Errorf("missing wake diagnostic")
			}
			diagnostic = record
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		check := renderWakeCheckSelfUpgradeV2(wakeCheckSelfUpgradeDecisionFromObservation(wakeCheckSelfUpgradeObservation{Present: true, Diagnostic: diagnostic}))
		if !check.Enabled || check.LastDecision == nil || check.LastDecision.Action != wakeSelfUpgradeActionUnchanged {
			t.Fatalf("wake check = %+v, want enabled and unchanged", check)
		}
	}
	if !cfg.selfUpgrade.Enabled || !cfg.selfUpgrade.disabledByShared {
		t.Fatalf("shared-off startup did not carry disabled state: %+v", cfg.selfUpgrade)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	maintain()
}

func TestSharedSwitchRecoveryRetriesAFailedDiagnostic(t *testing.T) {
	fixture := newWakeRestartFixture(t)
	state := selfUpgradeStateForUnchangedLocator(t)
	state.startupEnabled = state.Enabled
	state.killSwitch = selfupgrade.NewKillSwitch(false, nil)
	state.Enabled = false
	state.disabledByShared = true
	cfg := wakeConfig{
		root: fixture.root, me: fixture.agent, selfUpgrade: state,
		settings:                  defaultWakeSettings(),
		inspectTerminalGeneration: func() wakeLockInspection { return fixture.lock },
	}
	failedInspection := fixture.lock
	failedInspection.Lock.Generation = "owner changed between inspection and recording"
	cfg.inspectTerminalGeneration = func() wakeLockInspection { return failedInspection }
	err := maintainWakeSelfUpgradeAtLoopBoundary(
		&cfg, fixture.agentDir, fixedWakeAdmissionWatcher{errors: make(chan error)}, false, false,
	)
	if err == nil || !strings.Contains(err.Error(), "wake changed before self-upgrade diagnostic publication") {
		t.Fatalf("failed diagnostic write = %v", err)
	}
	if !cfg.selfUpgrade.disabledByShared || !cfg.selfUpgrade.Enabled {
		t.Fatalf("failed recovery lost marker or enabled state: %+v", cfg.selfUpgrade)
	}
	cfg.inspectTerminalGeneration = func() wakeLockInspection { return fixture.lock }
	if err := maintainWakeSelfUpgradeAtLoopBoundary(
		&cfg, fixture.agentDir, fixedWakeAdmissionWatcher{errors: make(chan error)}, false, false,
	); err != nil {
		t.Fatal(err)
	}
	if cfg.selfUpgrade.disabledByShared {
		t.Fatal("successful recovery retained the shared veto marker")
	}
	assertWakeSelfUpgradeDiagnosticAction(t, fixture, wakeSelfUpgradeActionUnchanged)
}

func TestWakeLocalDisableKeepsItsLegacySettingsContract(t *testing.T) {
	fixture := newWakeRestartFixture(t)
	removeWakeRestartRecordForTest(t, fixture)
	state := captureWakeSelfUpgradeStartupState("amq", false, wakeImageEvidenceV1{})
	state.startupEnabled = state.Enabled
	state.killSwitch = selfupgrade.NewKillSwitch(false, nil)
	cfg := wakeConfig{
		root: fixture.root, me: fixture.agent, selfUpgrade: state,
		settings:                  defaultWakeSettings(),
		inspectTerminalGeneration: func() wakeLockInspection { return fixture.lock },
	}
	plan, err := planWakeSettingsStartup([]byte(`{"schema":1,"settings":{"self_upgrade":true}}`), true, nil, observeWakeSettings(nil, false, nil), defaultWakeSettings(), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	cfg.settingsLayers = plan.layers
	if err := maintainWakeSelfUpgradeAtLoopBoundary(&cfg, fixture.agentDir, fixedWakeAdmissionWatcher{errors: make(chan error)}, false, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cfg.selfUpgrade.Reason, "--no-self-upgrade or AMQ_WAKE_NO_SELF_UPGRADE") {
		t.Fatalf("reason = %q, want legacy local-disable reason", cfg.selfUpgrade.Reason)
	}
	assertWakeSelfUpgradeDiagnosticAction(t, fixture, wakeSelfUpgradeActionDisabled)
	if err := fixture.agentDir.withFD(func(dirfd int) error {
		diagnostic, exists := readWakeSelfUpgradeDiagnosticAt(dirfd, fixture.agentDir, fixture.lock)
		if !exists || !strings.Contains(diagnostic.LastDecision.Reason, "restart to enable") {
			return fmt.Errorf("legacy local disable diagnostic = %+v", diagnostic)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !cfg.selfUpgrade.startupEnabled && cfg.selfUpgrade.disabledByShared {
		t.Fatal("local disable was mislabeled as the shared switch")
	}
}
