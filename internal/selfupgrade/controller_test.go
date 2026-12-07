package selfupgrade

import (
	"crypto/sha256"
	"encoding/hex"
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
	controllerCaptureCandidate = func(string) (controllerCandidateCapture, error) {
		return controllerCandidateCapture{evidence: candidateC}, nil
	}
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
	controllerCaptureCandidate = func(string) (controllerCandidateCapture, error) {
		return controllerCandidateCapture{evidence: candidateB}, nil
	}
	decision := f.controller.Check(now.Add(2 * time.Second))
	if decision.State != StateHeld {
		t.Fatalf("next Check = %#v, want held on B", decision)
	}
}

func TestControllerExplicitLocatorMustNameRunningImage(t *testing.T) {
	dir := t.TempDir()
	running := captureControllerTestImage(t, filepath.Join(dir, "running", "amq-keepalive"), "1.0.0")
	locator := filepath.Join(dir, "installed", "amq-keepalive")
	captureControllerTestImage(t, locator, "1.0.0")
	oldExecutable, oldCapture := controllerExecutable, controllerCaptureImage
	t.Cleanup(func() { controllerExecutable, controllerCaptureImage = oldExecutable, oldCapture })
	controllerExecutable = func() (string, error) { return running.ExecutionPath, nil }
	controllerCaptureImage = func(path, version string) (string, ImageEvidence, error) {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", ImageEvidence{}, err
		}
		return resolved, running, nil
	}
	c := NewController(Config{ProcessKey: "keepalive", BinaryName: "amq-keepalive", Locator: locator, RunningVersion: "1.0.0", StateDir: filepath.Join(dir, "state")})
	if status := c.Status(); status.Eligible || status.State != StateUnavailable || status.Reason != "installed locator does not name the running image" {
		t.Fatalf("explicit different locator Status = %#v, want exact unavailable identity refusal", status)
	}
}

func TestControllerExplicitLocatorAcceptsStoredCopyWithoutRecordedInstalledImage(t *testing.T) {
	dir := t.TempDir()
	contents := []byte("same running and installed content")
	digest := sha256.Sum256(contents)
	runningDir := filepath.Join(dir, "home", ".amq", "state", "versions", hex.EncodeToString(digest[:]))
	if err := os.MkdirAll(runningDir, 0o700); err != nil {
		t.Fatal(err)
	}
	runningPath := filepath.Join(runningDir, "amq-keepalive")
	locator := filepath.Join(dir, "installed", "amq-keepalive")
	if err := os.MkdirAll(filepath.Dir(locator), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{runningPath, locator} {
		if err := os.WriteFile(path, contents, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	running, err := CaptureImageEvidence(runningPath, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(dir, "home"))
	t.Setenv(EnvNoSelfUpgrade, "")
	t.Setenv(EnvInstalledImage, "")
	oldExecutable, oldCapture := controllerExecutable, controllerCaptureImage
	t.Cleanup(func() { controllerExecutable, controllerCaptureImage = oldExecutable, oldCapture })
	controllerExecutable = func() (string, error) { return runningPath, nil }
	controllerCaptureImage = func(path, version string) (string, ImageEvidence, error) {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", ImageEvidence{}, err
		}
		return resolved, running, nil
	}
	c := NewController(Config{ProcessKey: "keepalive", BinaryName: "amq-keepalive", Locator: locator, RunningVersion: "1.0.0", StateDir: filepath.Join(dir, "state")})
	if status := c.Status(); !status.Eligible || status.State == StateUnavailable {
		t.Fatalf("stored-copy explicit locator Status = %#v, want eligible with no recorded installed image", status)
	}
	if _, err := os.Stat(filepath.Join(dir, "state")); !os.IsNotExist(err) {
		t.Fatalf("accepted explicit locator created state before Arm: %v", err)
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
	t.Setenv("HOME", dir)
	t.Setenv(EnvNoSelfUpgrade, "")
	oldExec := controllerExecImage
	oldCapture := controllerCaptureCandidate
	oldExecutable := controllerExecutable
	oldRunning := controllerCaptureImage
	oldInvocation := controllerInvocation
	t.Cleanup(func() {
		controllerExecImage, controllerCaptureCandidate = oldExec, oldCapture
		controllerExecutable, controllerCaptureImage = oldExecutable, oldRunning
		controllerInvocation = oldInvocation
	})
	controllerInvocation = f.locator
	running := f.makeImage("running", runningVersion, "running image")
	controllerExecutable = func() (string, error) { return running.ExecutionPath, nil }
	controllerCaptureImage = func(path, version string) (string, ImageEvidence, error) { return path, running, nil }
	controllerCaptureCandidate = func(path string) (controllerCandidateCapture, error) {
		return captureControllerFixture(t, path, candidateVersion)
	}
	controllerExecImage = func(ImageEvidence, []string, []string) error { return errors.New("unexpected exec") }
	f.controller = NewController(Config{
		ProcessKey: "remote", RunningVersion: runningVersion,
		StateDir: filepath.Join(dir, "state"),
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

func (f *controllerFixture) readState() controllerState {
	f.t.Helper()
	state, err := readControllerState(f.controller.statePath)
	if err != nil {
		f.t.Fatal(err)
	}
	return state
}

func captureControllerFixture(t *testing.T, path, version string) (controllerCandidateCapture, error) {
	t.Helper()
	evidence, err := CaptureImageEvidence(path, version)
	if err != nil {
		return controllerCandidateCapture{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return controllerCandidateCapture{}, err
	}
	return controllerCandidateCapture{evidence: evidence, info: info}, nil
}
