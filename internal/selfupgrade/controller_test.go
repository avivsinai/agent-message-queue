package selfupgrade

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestControllerReadyArmReplacePreservesArgv(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	f := newControllerFixture(t, "1.0.0", "1.1.0")
	var got ImageEvidence
	var argv, env []string
	controllerExecImage = func(candidate ImageEvidence, gotArgv, gotEnv []string) error {
		got, argv, env = candidate, append([]string(nil), gotArgv...), append([]string(nil), gotEnv...)
		return nil
	}
	decision := f.controller.Check(now)
	if decision.State != StateReady || decision.Candidate.EmbeddedVersion != "1.1.0" {
		t.Fatalf("Check = %#v, want newer ready candidate", decision)
	}
	if err := f.controller.Arm(decision.Candidate, now); err != nil {
		t.Fatalf("Arm = %v", err)
	}
	if err := f.controller.Replace(now, []string{"amq-remote", "up", "--root", "/queue"}, []string{"HOME=/scratch/home"}); err != nil {
		t.Fatalf("Replace = %v", err)
	}
	if got.SHA256 != decision.Candidate.SHA256 {
		t.Fatalf("exec candidate = %q, want armed %q", got.SHA256, decision.Candidate.SHA256)
	}
	wantArgv := []string{"amq-remote", "up", "--root", "/queue"}
	if !reflect.DeepEqual(argv, wantArgv) {
		t.Fatalf("argv = %#v, want %#v", argv, wantArgv)
	}
	if len(env) != 2 || env[0] != "HOME=/scratch/home" || env[1] != EnvInstalledImage+"="+f.locator {
		t.Fatalf("env = %#v, want same environment plus installed locator", env)
	}
	state := f.readState()
	if len(state.Attempts) != 1 || !state.Attempts[0].Matches(f.candidate("1.1.0")) {
		t.Fatalf("attempts = %#v, want armed candidate preserved", state.Attempts)
	}
}

func TestControllerFreshUnsettledAttemptHoldsCandidate(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	f := newControllerFixture(t, "1.0.0", "1.1.0")
	if err := f.controller.Arm(f.candidate("1.1.0"), now); err != nil {
		t.Fatalf("Arm = %v", err)
	}
	if got := f.controller.Check(now.Add(time.Second)); got.State != StateHeld {
		t.Fatalf("Check = %#v, want held", got)
	}
	if err := f.controller.Arm(f.candidate("1.1.0"), now.Add(time.Second)); err == nil {
		t.Fatal("second Arm succeeded with a fresh unsettled attempt")
	}
	if attempts := f.readState().Attempts; len(attempts) != 1 || attempts[0].UnixTime != now.Unix() {
		t.Fatalf("attempts = %#v, want original arm", attempts)
	}
}

func TestControllerLocatorReplacementRetainsAttemptAndHoldsCandidate(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	f := newControllerFixture(t, "1.0.0", "1.1.0")
	candidateB := f.candidate("1.1.0")
	if err := f.controller.Arm(candidateB, now); err != nil {
		t.Fatalf("Arm = %v", err)
	}
	candidateC := f.makeImage("candidate-c", "1.2.0", "different newer image")
	controllerCaptureCandidate = func(string) (ImageEvidence, error) { return candidateC, nil }
	controllerExecImage = func(ImageEvidence, []string, []string) error {
		t.Fatal("exec ran for a different locator candidate")
		return nil
	}
	if err := f.controller.Replace(now.Add(time.Second), []string{"amq-remote"}, nil); err == nil {
		t.Fatal("Replace succeeded when locator no longer held the armed image")
	}
	attempts := f.readState().Attempts
	if len(attempts) != 1 || !attempts[0].Matches(candidateB) || attempts[0].Status != AttemptStatusAttempt {
		t.Fatalf("attempts = %#v, want retained B arm", attempts)
	}
	controllerCaptureCandidate = func(string) (ImageEvidence, error) { return candidateB, nil }
	decision := f.controller.Check(now.Add(2 * time.Second))
	if decision.State != StateHeld {
		t.Fatalf("next Check = %#v, want held on B", decision)
	}
}

func TestControllerKillSwitchEditDisablesLive(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	f := newControllerFixture(t, "1.0.0", "1.1.0")
	if got := f.controller.Check(now); got.State != StateReady {
		t.Fatalf("initial Check = %#v, want ready", got)
	}
	path := filepath.Join(f.dir, ".amq", "self-upgrade.json")
	f.writeSettings(path, `{"schema":1,"settings":{"self_upgrade":false}}`)
	if got := f.controller.Check(now.Add(time.Second)); got.State != StateDisabled {
		t.Fatalf("after false Check = %#v, want live disabled", got)
	}
	status := f.controller.Status()
	if status.Enabled || !strings.Contains(status.DisabledReason, "self-upgrade.json") {
		t.Fatalf("Status = %#v, want live switch disabled", status)
	}
	f.writeSettings(path, `{"schema":1,"settings":{"self_upgrade":true}}`)
	if got := f.controller.Check(now.Add(2 * time.Second)); got.State != StateReady {
		t.Fatalf("after true Check = %#v, want live ready", got)
	}
	f.writeSettings(path, `{bad`)
	if got := f.controller.Check(now.Add(3 * time.Second)); got.State != StateReady {
		t.Fatalf("refused edit Check = %#v, want retained good true", got)
	}
}

func TestControllerSettleUsesRunningImageNotLocator(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	f := newControllerFixture(t, "1.2.0", "1.3.0")
	armed := f.candidate("1.2.0")
	// A Darwin replacement captures the store copy's digest, not the process
	// that inspected the installed link before it.
	f.controller.incumbent = armed
	if err := writeControllerState(f.controller.statePath, controllerState{Schema: 1, Attempts: []Attempt{NewAttempt(armed, now)}}); err != nil {
		t.Fatal(err)
	}
	f.makeImage("unrelated", "1.4.0", "different installed content")
	if err := f.controller.Settle(now.Add(time.Second)); err != nil {
		t.Fatalf("Settle = %v", err)
	}
	if state := f.readState(); len(state.Attempts) != 1 || state.Attempts[0].Status != AttemptStatusSettled || !state.Attempts[0].Matches(armed) {
		t.Fatalf("attempts = %#v, want running image settled", state.Attempts)
	}
	state := f.readState()
	state.Attempts[0].Status = AttemptStatusAttempt
	if err := writeControllerState(f.controller.statePath, state); err != nil {
		t.Fatal(err)
	}
	f.controller.incumbent.SHA256 = "sha256:" + strings.Repeat("f", 64)
	if err := f.controller.Settle(now.Add(2 * time.Second)); err != nil {
		t.Fatalf("Settle without matching running record = %v", err)
	}
	if state := f.readState(); state.Attempts[0].Status != AttemptStatusAttempt {
		t.Fatalf("attempts = %#v, want not settled from locator", state.Attempts)
	}
}

type controllerFixture struct {
	t          *testing.T
	controller *Controller
	dir        string
	locator    string
	installed  string
}

func newControllerFixture(t *testing.T, runningVersion, candidateVersion string) *controllerFixture {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	f := &controllerFixture{t: t, dir: dir, locator: filepath.Join(dir, "installed")}
	f.installed = f.makeImageAt(f.locator, candidateVersion, "installed image").ExecutionPath
	oldExec := controllerExecImage
	oldCapture := controllerCaptureCandidate
	oldExecutable := controllerExecutable
	oldRunning := controllerCaptureImage
	t.Cleanup(func() {
		controllerExecImage, controllerCaptureCandidate = oldExec, oldCapture
		controllerExecutable, controllerCaptureImage = oldExecutable, oldRunning
	})
	running := f.makeImage("running", runningVersion, "running image")
	controllerExecutable = func() (string, error) { return running.ExecutionPath, nil }
	controllerCaptureImage = func(path, version string) (ImageEvidence, error) { return running, nil }
	controllerCaptureCandidate = func(path string) (ImageEvidence, error) {
		return CaptureImageEvidence(path, candidateVersion)
	}
	controllerExecImage = func(ImageEvidence, []string, []string) error { return errors.New("unexpected exec") }
	switcher := newKillSwitchAt(dir, false, nil)
	f.controller = NewController(Config{
		ProcessKey: "remote", RunningVersion: runningVersion, Locator: f.locator, StateDir: filepath.Join(dir, "state"),
		KillSwitch: func() (bool, string) {
			enabled, disabledReason := switcher.read()
			return !enabled, disabledReason
		},
	})
	return f
}

func (f *controllerFixture) makeImage(name, version, contents string) ImageEvidence {
	return f.makeImageAt(filepath.Join(f.dir, name), version, contents)
}

func (f *controllerFixture) makeImageAt(path, version, contents string) ImageEvidence {
	f.t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o700); err != nil {
		f.t.Fatal(err)
	}
	evidence, err := CaptureImageEvidence(path, version)
	if err != nil {
		f.t.Fatal(err)
	}
	return evidence
}

func (f *controllerFixture) candidate(version string) ImageEvidence {
	return f.makeImageAt(f.installed, version, "installed image")
}

func (f *controllerFixture) writeSettings(path, value string) {
	f.t.Helper()
	if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *controllerFixture) readState() controllerState {
	f.t.Helper()
	state, err := readControllerState(f.controller.statePath)
	if err != nil {
		f.t.Fatal(err)
	}
	return state
}
