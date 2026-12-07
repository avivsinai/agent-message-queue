package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

type upRefreshController interface {
	Check(time.Time) selfupgrade.Decision
	Arm(selfupgrade.ImageEvidence, time.Time) error
	Replace(time.Time, []string, []string) error
	Settle(time.Time) error
}

type upRefreshDriver struct {
	ctrl upRefreshController
	argv []string
	env  []string
	now  func() time.Time
	logf func(string, ...any)
	last time.Time
}

func newUpController(root, runningVersion string, noSelfUpgrade bool) *selfupgrade.Controller {
	return selfupgrade.NewController(selfupgrade.Config{
		ProcessKey: "bridge-up", BinaryName: "amq-bridge", RunningVersion: runningVersion,
		NoSelfUpgrade: noSelfUpgrade, Logger: log.New(os.Stderr, "amq-bridge: ", 0),
		StateDir: filepath.Join(root, "bridge"),
	})
}

// armReady returns cleanup work, never permission to discard an in-flight tick.
// The caller finishes its normal stop before replacement.
func (d *upRefreshDriver) armReady() (func(), error) {
	if d == nil || d.ctrl == nil {
		return nil, nil
	}
	now := d.now()
	if !d.last.IsZero() && now.Sub(d.last) < 30*time.Second {
		return nil, nil
	}
	d.last = now
	decision := d.ctrl.Check(now)
	if decision.State != selfupgrade.StateReady {
		return nil, nil
	}
	if err := d.ctrl.Arm(decision.Candidate, now); err != nil {
		d.logf("amq-bridge: self-refresh arm: %v", err)
		return nil, nil
	}
	return func() {
		if err := d.ctrl.Replace(now, d.argv, d.env); err != nil {
			d.logf("amq-bridge: self-refresh returned; continuing on the current image: %v", err)
		}
	}, nil
}

func (d *upRefreshDriver) settle() error {
	if d == nil || d.ctrl == nil {
		return nil
	}
	return d.ctrl.Settle(d.now())
}

type upRefresher interface {
	armReady() (func(), error)
	settle() error
}

type upRefreshStatus struct {
	running   string
	installed string
	disabled  string
	predates  bool
	pid       int
}

func (s *upRefreshStatus) line(binary string) string {
	if s == nil {
		return ""
	}
	if s.predates {
		return fmt.Sprintf("up pid %d predates self-refresh; restart %s up once", s.pid, binary)
	}
	if s.running != "" && s.installed != "" && selfupgrade.VersionStrictlyNewer(s.running, s.installed) && s.disabled != "" {
		return fmt.Sprintf("up pid %d runs %s %s; installed is %s; self-refresh is off (%s); restart %s up to move to %s", s.pid, binary, s.running, s.installed, s.disabled, binary, s.installed)
	}
	return ""
}

func printUpRefresh(root, binary string) {
	if line := readUpRefreshStatus(root).line(binary); line != "" {
		fmt.Println(line)
	}
}
