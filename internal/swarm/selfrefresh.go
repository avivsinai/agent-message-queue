package swarm

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

type bridgeController interface {
	Check(time.Time) selfupgrade.Decision
	Arm(selfupgrade.ImageEvidence, time.Time) error
	Replace(time.Time, []string, []string) error
	Settle(time.Time) error
}

type bridgeRefresher interface {
	settle() error
	armReady() (func(), error)
	processKey() string
}

type noopBridgeRefresh struct{}

func (noopBridgeRefresh) settle() error             { return nil }
func (noopBridgeRefresh) armReady() (func(), error) { return nil, nil }
func (noopBridgeRefresh) processKey() string        { return "" }

type bridgeRefreshDriver struct {
	ctrl    bridgeController
	key     string
	now     func() time.Time
	argv    []string
	env     []string
	logf    func(string, ...any)
	last    time.Time
	settled bool
}

func newBridgeRefresher(cfg BridgeConfig) bridgeRefresher {
	if cfg.Version == "" {
		return noopBridgeRefresh{}
	}
	key := fmt.Sprintf("swarm-bridge.%d", os.Getpid())
	return &bridgeRefreshDriver{key: key, ctrl: selfupgrade.NewController(selfupgrade.Config{
		ProcessKey: key, BinaryName: "amq", RunningVersion: cfg.Version,
		NoSelfUpgrade: cfg.NoSelfUpgrade, Logger: log.New(os.Stderr, "amq swarm bridge: ", 0),
		StateDir: filepath.Join(cfg.StateDir, "meta"),
	}), now: time.Now, argv: os.Args, env: os.Environ(), logf: func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }}
}

func (d *bridgeRefreshDriver) processKey() string {
	if d == nil {
		return ""
	}
	return d.key
}

func (d *bridgeRefreshDriver) armReady() (func(), error) {
	if d == nil || d.ctrl == nil || !d.settled {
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
		return nil, fmt.Errorf("arm self-refresh: %w", err)
	}
	return func() {
		if err := d.ctrl.Replace(now, d.argv, d.env); err != nil {
			d.logf("amq swarm bridge: self-refresh returned; continuing on the current image: %v", err)
		}
	}, nil
}

func (d *bridgeRefreshDriver) settle() error {
	if d == nil || d.ctrl == nil || d.settled {
		return nil
	}
	if err := d.ctrl.Settle(d.now()); err != nil {
		return err
	}
	d.settled = true
	return nil
}
