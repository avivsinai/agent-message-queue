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

func TestWakeSelfUpgradeSharedSwitchAppliesLive(t *testing.T) {
	fixture := newWakeRestartFixture(t)
	removeWakeRestartRecordForTest(t, fixture)
	state := selfUpgradeStateForCandidate(t, writeWakeSelfUpgradeCandidate(t, t.TempDir(), "candidate"))
	state.startupEnabled = state.Enabled
	state.killSwitch = selfupgrade.NewKillSwitch(false, nil)
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".amq", "self-upgrade.json")
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := wakeConfig{
		me: fixture.agent, root: fixture.root, injectMode: wakeInjectModeNone,
		wakeOwner: &fixture.owner, terminalGeneration: fixture.lock.Lock.Generation,
		terminalImageVersion: fixture.lock.Lock.ImageVersion,
		retainedAgent:        fixture.agentDir, retainedInbox: fixture.inboxDir,
		selfUpgrade: state, settings: defaultWakeSettings(),
		inspectTerminalGeneration: func() wakeLockInspection { return inspectWakeLock(fixture.root, fixture.agent) },
	}
	watcher := fixedWakeAdmissionWatcher{errors: make(chan error)}
	for _, tc := range []struct {
		name       string
		content    string
		wantAction string
		env        bool
	}{
		{name: "off applies live", content: `{"schema":1,"settings":{"self_upgrade":false}}`, wantAction: wakeSelfUpgradeActionDisabled},
		{name: "refused edit retains off", content: `{bad`, wantAction: wakeSelfUpgradeActionDisabled},
		{name: "on resumes candidate discovery", content: `{"schema":1,"settings":{"self_upgrade":true}}`, wantAction: wakeSelfUpgradeActionNoCandidate},
		{name: "shared environment off", content: `{"schema":1,"settings":{"self_upgrade":true}}`, wantAction: wakeSelfUpgradeActionDisabled, env: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env {
				t.Setenv(selfupgrade.EnvNoSelfUpgrade, "1")
				cfg.selfUpgrade.killSwitch = selfupgrade.NewKillSwitch(false, nil)
			}
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := maintainWakeSelfUpgradeAtLoopBoundary(&cfg, fixture.agentDir, watcher, false, false); err != nil {
				t.Fatal(err)
			}
			if err := fixture.agentDir.withFD(func(dirfd int) error {
				diagnostic, exists := readWakeSelfUpgradeDiagnosticAt(dirfd, fixture.agentDir, fixture.lock)
				if !exists || diagnostic.LastDecision.Action != tc.wantAction {
					return fmt.Errorf("diagnostic action = %+v, want %s", diagnostic, tc.wantAction)
				}
				if tc.wantAction == wakeSelfUpgradeActionDisabled {
					source := "~/.amq/self-upgrade.json"
					if tc.env {
						source = selfupgrade.EnvNoSelfUpgrade
					}
					if diagnostic.Enabled || !strings.Contains(diagnostic.LastDecision.Reason, source) ||
						!strings.Contains(diagnostic.LastDecision.Reason, "wake restart") {
						return fmt.Errorf("disabled diagnostic = %+v, want source and restart command", diagnostic)
					}
					check := renderWakeCheckSelfUpgradeV2(wakeCheckSelfUpgradeDecisionFromObservation(
						wakeCheckSelfUpgradeObservation{Present: true, Diagnostic: diagnostic},
					))
					if check.Enabled || check.LastDecision == nil ||
						!strings.Contains(check.LastDecision.Reason, source) ||
						!strings.Contains(check.LastDecision.Reason, "wake restart") {
						return fmt.Errorf("check self_upgrade = %+v, want source and restart command", check)
					}
				} else if !diagnostic.Enabled {
					return fmt.Errorf("shared switch re-enabled diagnostic = %+v", diagnostic)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
