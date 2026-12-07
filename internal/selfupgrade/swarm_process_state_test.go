package selfupgrade

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestSwarmPIDProcessKeysPreserveIndependentArmedRecords(t *testing.T) {
	f := newControllerFixture(t, "1.0.0", "1.1.0")
	const replaced = "replacement reached"
	controllerExecImage = func(ImageEvidence, []string, []string) error {
		return errors.New(replaced)
	}
	stateDir := filepath.Join(f.dir, "state")
	controller := func(processKey, runningVersion string) *Controller {
		return NewController(Config{ProcessKey: processKey, RunningVersion: runningVersion, Locator: f.locator, StateDir: stateDir})
	}
	now := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
	a := controller("swarm-bridge.501", "1.0.0")
	b := controller("swarm-bridge.502", "1.0.0")
	decisionA, decisionB := a.Check(now), b.Check(now)
	if decisionA.State != StateReady || decisionB.State != StateReady {
		t.Fatalf("readiness = %v, %v", decisionA.State, decisionB.State)
	}
	if err := a.Arm(decisionA.Candidate, now); err != nil {
		t.Fatal(err)
	}
	if err := b.Arm(decisionB.Candidate, now); err != nil {
		t.Fatal(err)
	}
	running := f.makeImage("settled-a", "1.1.0", "new A image")
	controllerCaptureImage = func(path, _ string) (string, ImageEvidence, error) { return path, running, nil }
	settledA := controller("swarm-bridge.501", "1.1.0")
	if err := settledA.Settle(now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	state, err := readControllerState(b.statePath)
	if err != nil {
		t.Fatal(err)
	}
	if state.Armed == nil || *state.Armed != RefusedCandidateFromEvidence(decisionB.Candidate) {
		t.Fatalf("A changed B's independent armed record: %+v", state.Armed)
	}
	if err := b.Replace(now.Add(time.Second), []string{"amq", "swarm", "bridge", "--me", "codex"}, []string{"HOME=scratch"}); err == nil || errors.Is(err, ErrNoArmedAttempt) || err.Error() != replaced {
		t.Fatalf("B replacement = %v, want its armed execution boundary", err)
	}
}
