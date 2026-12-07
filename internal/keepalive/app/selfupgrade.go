package app

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

var superviseRunFromStore = selfupgrade.RunFromStore

type refreshController interface {
	Check(time.Time) selfupgrade.Decision
	Arm(selfupgrade.ImageEvidence, time.Time) error
	Replace(time.Time, []string, []string) error
	Settle(time.Time) error
	Status() selfupgrade.Status
}

type selfUpgradeDriver struct {
	ctrl          refreshController // nil: no replacement in this process
	noSelfUpgrade bool              // the --no-self-upgrade flag, restart-only
	unavailable   string            // start reason, logged one time
	settled       bool              // Settle returned nil one time
	lastNote      string            // last held or unavailable text logged
	now           func() time.Time
	// settings.json gate: the fields that settings.go uses today
	settingsPath       string
	settingsSeen       bool
	settingsObserved   keepaliveSettingsRead
	disabledBySettings bool
	sharedNotice       bool
}

func newSelfUpgradeDriver(registryPath, locator, version string, noSelfUpgrade bool, stderr io.Writer) *selfUpgradeDriver {
	if locator == "" {
		locator = selfupgrade.DefaultLocator()
	}
	if stderr == nil {
		stderr = io.Discard
	}
	ctrl := selfupgrade.NewController(selfupgrade.Config{
		ProcessKey: "keepalive", BinaryName: "amq-keepalive",
		RunningVersion: version, Locator: locator,
		StateDir: filepath.Dir(registryPath), NoSelfUpgrade: noSelfUpgrade,
		Logger: log.New(stderr, "amq-keepalive: ", 0),
	})
	driver := &selfUpgradeDriver{ctrl: ctrl, noSelfUpgrade: noSelfUpgrade, now: time.Now}
	status := ctrl.Status()
	if status.Enabled && !status.Eligible && status.Reason != "" {
		driver.unavailable = status.Reason
	}
	if !noSelfUpgrade && status.State != selfupgrade.StateUnavailable {
		path, err := filepath.Abs(locator)
		if err != nil {
			driver.ctrl = nil
			driver.unavailable = "clean up self-upgrade stages: " + err.Error()
		} else if err := selfupgrade.CleanupStages(filepath.Clean(path)); err != nil {
			driver.ctrl = nil
			driver.unavailable = fmt.Sprintf("clean up self-upgrade stages: %v", err)
		}
	}
	return driver
}

func selfUpgradeDefaultLocator() string {
	if len(os.Args) > 0 {
		argv0 := strings.TrimSpace(os.Args[0])
		if argv0 != "" {
			if resolved, err := exec.LookPath(argv0); err == nil {
				return resolved
			}
			return argv0
		}
	}
	return executablePath()
}

func (d *selfUpgradeDriver) settle() error {
	if d.ctrl == nil || d.settled {
		return nil
	}
	if err := d.ctrl.Settle(d.now()); err != nil {
		return err
	}
	d.settled = true
	return nil
}

func (d *selfUpgradeDriver) maintain(ctx context.Context) error {
	if d.noSelfUpgrade {
		return nil
	}
	if d.ctrl != nil && !d.ctrl.Status().Enabled {
		d.lastNote = ""
		return nil
	}
	if d.ctrl == nil || d.disabledBySettings || ctxDone(ctx) {
		return nil
	}
	now := d.now()
	decision := d.ctrl.Check(now)
	if decision.State != selfupgrade.StateReady {
		switch decision.State {
		case selfupgrade.StateNone, selfupgrade.StateDisabled:
			d.lastNote = ""
			return nil
		}
		if decision.State == "" {
			d.lastNote = ""
			return nil
		}
		note := fmt.Sprintf("%s: %s", decision.State, decision.Reason)
		if note == d.lastNote || decision.Reason == "" {
			return nil
		}
		d.lastNote = note
		return fmt.Errorf("self-upgrade deferred: %s", note)
	}
	d.lastNote = ""
	if ctxDone(ctx) {
		return nil
	}
	if err := d.ctrl.Arm(decision.Candidate, now); err != nil {
		return fmt.Errorf("self-upgrade deferred: %w", err)
	}
	if err := d.ctrl.Replace(now, os.Args, os.Environ()); err != nil {
		return fmt.Errorf("exec newer self-upgrade image: %w", err)
	}
	return nil
}

func ctxDone(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	select {
	case <-ctx.Done():
		return true
	default:
		return false
	}
}
