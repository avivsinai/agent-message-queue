package selfupgrade

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestKillSwitchDefaultAndLastGoodOff(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv(EnvNoSelfUpgrade, "")
	logs := &strings.Builder{}
	switcher := NewKillSwitch(false, log.New(logs, "", 0))
	if off, source := switcher.Off(); off || source != "" {
		t.Fatalf("default Off = (%v,%q), want off=false", off, source)
	}
	path := filepath.Join(home, ".amq", "self-upgrade.json")
	for _, enabled := range []bool{false, true} {
		value := "false"
		if enabled {
			value = "true"
		}
		if err := os.WriteFile(path, []byte(`{"schema":1,"settings":{"self_upgrade":`+value+`}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if off, _ := switcher.Off(); off != !enabled {
			t.Fatalf("self_upgrade enabled=%v: off=%v, want %v", enabled, off, !enabled)
		}
		if err := os.WriteFile(path, []byte(`{bad`), 0o600); err != nil {
			t.Fatal(err)
		}
		if off, _ := switcher.Off(); off != !enabled {
			t.Fatalf("refused edit enabled=%v: off=%v, want %v", enabled, off, !enabled)
		}
	}
	if got := strings.Count(logs.String(), "last good value"); got != 2 {
		t.Fatalf("refusal log count = %d, want one per changed bad edit: %q", got, logs.String())
	}
	switcher.Off()
	if got := strings.Count(logs.String(), "last good value"); got != 2 {
		t.Fatalf("unchanged bad edit logged again: %q", logs.String())
	}
}

// Regression: PR #2695 review (comment 7817046022), status must share controller decisions without creating refresh state.
func TestCheckInstalledRefreshDecidesReadOnly(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	f := newControllerFixture(t, "1.0.0", "1.1.0")
	config := Config{ProcessKey: "remote", RunningVersion: "1.0.0", Locator: f.locator, StateDir: filepath.Join(f.dir, "state")}
	if decision := CheckInstalledRefresh(config, true, now); decision.State != StateReady {
		t.Fatalf("newer installed decision = %#v, want ready", decision)
	}
	if _, err := os.Stat(config.StateDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only check created state: %v", err)
	}
	config.RunningVersion = "1.1.0"
	if decision := CheckInstalledRefresh(config, true, now); decision.State != StateNone {
		t.Fatalf("same-version decision = %#v, want none", decision)
	}
	config.RunningVersion = "1.0.0"
	if decision := CheckInstalledRefresh(config, false, now); decision.State != StateNone {
		t.Fatalf("incapable publisher decision = %#v, want none", decision)
	}
	t.Setenv(EnvNoSelfUpgrade, "1")
	if decision := CheckInstalledRefresh(config, true, now); decision.State != StateDisabled {
		t.Fatalf("disabled decision = %#v, want disabled", decision)
	}
	t.Setenv(EnvNoSelfUpgrade, "")
	if err := f.controller.Arm(f.candidate("1.1.0"), now); err != nil {
		t.Fatal(err)
	}
	if decision := CheckInstalledRefresh(config, true, now.Add(time.Second)); decision.State != StateHeld {
		t.Fatalf("held decision = %#v, want held", decision)
	}
}

func TestControllerStartThroughSymlinkAndPIDKey(t *testing.T) {
	dir := t.TempDir()
	running := captureControllerTestImage(t, filepath.Join(dir, "amq-board"), "1.0.0")
	link := filepath.Join(dir, "installed", "amq-board")
	if err := os.Mkdir(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(running.ExecutionPath, link); err != nil {
		t.Fatal(err)
	}
	oldExecutable, oldCapture := controllerExecutable, controllerCaptureImage
	t.Cleanup(func() { controllerExecutable, controllerCaptureImage = oldExecutable, oldCapture })
	controllerExecutable = func() (string, error) { return link, nil }
	resolvedRunning, err := filepath.EvalSymlinks(running.ExecutionPath)
	if err != nil {
		t.Fatal(err)
	}
	seen := ""
	controllerCaptureImage = func(path, version string) (string, ImageEvidence, error) {
		path, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", ImageEvidence{}, err
		}
		path, err = canonicalControllerPath(path)
		if err != nil {
			return "", ImageEvidence{}, err
		}
		seen = path
		evidence, err := CaptureImageEvidence(path, version)
		return path, evidence, err
	}
	c := NewController(Config{ProcessKey: "board-serve.10234", BinaryName: "amq-board", RunningVersion: "1.0.0", StateDir: filepath.Join(dir, "fresh-state")})
	if c.reason != "" || seen != resolvedRunning {
		t.Fatalf("symlink capture reason=%q path=%q, want %q", c.reason, seen, resolvedRunning)
	}
	if status := c.Status(); status.RunningVersion != "1.0.0" || !status.Eligible {
		t.Fatalf("startup Status = %#v, want eligible running version", status)
	}
	if _, err := os.Stat(filepath.Join(dir, "fresh-state")); !os.IsNotExist(err) {
		t.Fatalf("NewController created state directory: %v", err)
	}
	bad := NewController(Config{ProcessKey: "../x", RunningVersion: "1.0.0", StateDir: filepath.Join(dir, "bad")})
	if bad.reason == "" || (bad.statePath != filepath.Clean(filepath.Join(dir, "bad")) && bad.statePath != "") {
		t.Fatalf("bad key accepted or escaped state directory: reason=%q state=%q", bad.reason, bad.statePath)
	}
	if c.Check(time.Now()).State != StateUnavailable {
		t.Fatal("nonexistent locator should be unavailable, not a created candidate")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() == "fresh-state" || entry.Name() == "bad" {
			t.Fatalf("Check/NewController created %s", entry.Name())
		}
	}
}

func TestControllerCheckCreatesNothingAndMemoizesRead(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	f := newControllerFixture(t, "1.0.0", "1.1.0")
	calls := 0
	oldCapture := controllerCaptureCandidate
	t.Cleanup(func() { controllerCaptureCandidate = oldCapture })
	controllerCaptureCandidate = func(path string) (controllerCandidateCapture, error) {
		calls++
		return captureControllerFixture(t, path, "1.1.0")
	}
	if got := f.controller.Check(now); got.State != StateReady {
		t.Fatalf("first Check = %#v, want ready", got)
	}
	if got := f.controller.Check(now.Add(time.Second)); got.State != StateReady || calls != 1 {
		t.Fatalf("memoized Check = %#v, capture calls=%d, want one", got, calls)
	}
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() == "state" {
			t.Fatal("read-only Check created state directory")
		}
	}
	if err := f.controller.Arm(f.candidate("1.1.0"), now); err != nil {
		t.Fatal(err)
	}
	if got := f.controller.Check(now.Add(2 * time.Second)); got.State != StateHeld || calls != 3 {
		t.Fatalf("held after Arm = %#v, capture calls=%d, want initial, Arm proof, then held capture", got, calls)
	}
	if got := f.controller.Check(now.Add(3 * time.Second)); got.State != StateHeld || calls != 3 {
		t.Fatalf("steady-state Check = %#v, capture calls=%d, want two", got, calls)
	}
}

func TestControllerReplaceRequiresSingleArmedHandOff(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	f := newControllerFixture(t, "1.0.0", "1.1.0")
	oldExec := controllerExecImage
	t.Cleanup(func() { controllerExecImage = oldExec })
	controllerExecImage = func(ImageEvidence, []string, []string) error {
		t.Fatal("no handoff must not execute")
		return nil
	}
	if err := f.controller.Replace(now, []string{"amq-remote"}, nil); !errors.Is(err, ErrNoArmedAttempt) {
		t.Fatalf("Replace without arm = %v, want ErrNoArmedAttempt", err)
	}
	candidate := f.candidate("1.1.0")
	if err := f.controller.Arm(candidate, now); err != nil {
		t.Fatal(err)
	}
	state := f.readState()
	if state.Armed == nil || *state.Armed != RefusedCandidateFromEvidence(candidate) {
		t.Fatalf("armed = %#v, want one handoff", state.Armed)
	}
	controllerExecImage = func(ImageEvidence, []string, []string) error { return errors.New("verification refused") }
	if err := f.controller.Replace(now, []string{"amq-remote"}, nil); err == nil {
		t.Fatal("Replace refusal returned nil")
	}
	state = f.readState()
	if len(state.Attempts) != 1 || state.Attempts[0].Status != AttemptStatusAttempt || state.Armed != nil {
		t.Fatalf("post refusal state = %#v, want arm consumed and attempt held", state)
	}
	if got := f.controller.Check(now.Add(time.Second)); got.State != StateHeld {
		t.Fatalf("post refusal Check = %#v, want held candidate", got)
	}
	if err := f.controller.Replace(now, []string{"amq-remote"}, nil); !errors.Is(err, ErrNoArmedAttempt) {
		t.Fatalf("stray refresh Replace = %v, want ErrNoArmedAttempt", err)
	}
}

func TestControllerReplaceDisarmsWithoutRefusingPreExec(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	f := newControllerFixture(t, "1.0.0", "1.1.0")
	candidate := f.candidate("1.1.0")
	if err := f.controller.Arm(candidate, now); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, ".amq", "self-upgrade.json"), []byte(`{"schema":1,"settings":{"self_upgrade":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.controller.Replace(now, []string{"amq-remote"}, nil); err == nil {
		t.Fatal("expected disabled Replace to return")
	}
	state := f.readState()
	if state.Armed != nil || len(state.RefusedCandidates) != 0 {
		t.Fatalf("pre-exec refusal or armed residue: %+v", state)
	}
	if err := os.WriteFile(filepath.Join(f.dir, ".amq", "self-upgrade.json"), []byte(`{"schema":1,"settings":{"self_upgrade":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.controller.Arm(candidate, now); err == nil {
		t.Fatal("retained attempt must still block a second arm")
	}
	if err := f.controller.Replace(now, []string{"amq-remote"}, nil); !errors.Is(err, ErrNoArmedAttempt) {
		t.Fatalf("consumed handoff = %v", err)
	}
}

func TestControllerReplaceConsumesBeforeExec(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	f := newControllerFixture(t, "1.0.0", "1.1.0")
	oldExec := controllerExecImage
	t.Cleanup(func() { controllerExecImage = oldExec })
	if err := f.controller.Arm(f.candidate("1.1.0"), now); err != nil {
		t.Fatal(err)
	}
	controllerExecImage = func(ImageEvidence, []string, []string) error { return nil }
	if err := f.controller.Replace(now, []string{"amq-remote"}, nil); err != nil {
		t.Fatal(err)
	}
	if state := f.readState(); state.Armed != nil || len(state.RefusedCandidates) != 0 {
		t.Fatalf("consumed handoff = %+v", state)
	}
	if err := f.controller.Replace(now, []string{"amq-remote"}, nil); !errors.Is(err, ErrNoArmedAttempt) {
		t.Fatalf("second Replace = %v", err)
	}
	state := f.readState()
	armed := RefusedCandidateFromEvidence(f.candidate("1.1.0"))
	state.Armed = &armed
	if err := writeControllerState(f.controller.statePath, state); err != nil {
		t.Fatal(err)
	}
	f.controller.incumbent = f.candidate("1.1.0")
	if err := f.controller.Replace(now, []string{"amq-remote"}, nil); !errors.Is(err, ErrNoArmedAttempt) {
		t.Fatalf("same incumbent = %v", err)
	}
}

func TestControllerReplaceChecksHandoffBeforeArguments(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	t.Run("disabledNoHandoff", func(t *testing.T) {
		f := newControllerFixture(t, "1.0.0", "1.1.0")
		if err := os.WriteFile(filepath.Join(f.dir, ".amq", "self-upgrade.json"), []byte(`{"schema":1,"settings":{"self_upgrade":false}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := f.controller.Replace(now, []string{"amq-remote"}, nil); !errors.Is(err, ErrNoArmedAttempt) {
			t.Fatalf("unarmed classification = %v", err)
		}
	})
	t.Run("invalidInvocationConsumesHandoff", func(t *testing.T) {
		f := newControllerFixture(t, "1.0.0", "1.1.0")
		d := f.controller.Check(now)
		if err := f.controller.Arm(d.Candidate, now); err != nil {
			t.Fatal(err)
		}
		if err := f.controller.Replace(now, nil, nil); err == nil {
			t.Fatal("empty argv accepted")
		}
		if s := f.readState(); s.Armed != nil || len(s.Attempts) != 1 {
			t.Fatalf("invalid invocation state = %#v", s)
		}
	})
}

func TestControllerReplaceUnarmedClassifiesUnavailableEvidence(t *testing.T) {
	f := newControllerFixture(t, "1.0.0", "1.1.0")
	f.controller.reason = "running image unavailable"
	if err := f.controller.Replace(time.Unix(1_700_000_000, 0), []string{"amq-remote"}, nil); !errors.Is(err, ErrNoArmedAttempt) {
		t.Fatalf("unarmed ordinary exit = %v", err)
	}
}

func TestControllerReplaceWrapsUnreadableHandoff(t *testing.T) {
	f := newControllerFixture(t, "1.0.0", "1.1.0")
	if err := os.MkdirAll(filepath.Dir(f.controller.statePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.controller.statePath, []byte("not JSON"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.controller.Replace(time.Unix(1_700_000_000, 0), []string{"amq-remote"}, nil); !errors.Is(err, ErrHandoffUnreadable) || errors.Is(err, ErrNoArmedAttempt) {
		t.Fatalf("unreadable record = %v", err)
	}
}

func TestControllerConsumedHandoffClassifiesUnavailableEvidence(t *testing.T) {
	f := newControllerFixture(t, "1.0.0", "1.1.0")
	candidate := f.candidate("1.1.0")
	state := controllerState{Attempts: []Attempt{{Status: AttemptStatusAttempt, Candidate: RefusedCandidateFromEvidence(candidate), UnixTime: 1_700_000_000}}}
	if err := writeControllerState(f.controller.statePath, state); err != nil {
		t.Fatal(err)
	}
	f.controller.reason = "running image unavailable"
	if err := f.controller.Replace(time.Unix(1_700_000_001, 0), []string{"amq-remote"}, nil); !errors.Is(err, ErrNoArmedAttempt) {
		t.Fatalf("consumed handoff ordinary exit = %v", err)
	}
}

func TestControllerArmRejectsSupersededDecision(t *testing.T) {
	f := newControllerFixture(t, "1.0.0", "1.1.0")
	before := f.controller.Check(time.Unix(1_700_000_000, 0))
	later := f.makeImage("release-two", "1.2.0", "second fixture release")
	old := controllerCaptureCandidate
	t.Cleanup(func() { controllerCaptureCandidate = old })
	controllerCaptureCandidate = func(string) (controllerCandidateCapture, error) {
		return controllerCandidateCapture{evidence: later}, nil
	}
	f.controller.last = nil
	f.controller.decision = Decision{State: StateReady, Candidate: later}
	if err := f.controller.Arm(before.Candidate, time.Unix(1_700_000_000, 0)); err == nil || len(f.readState().Attempts) != 0 {
		t.Fatal("superseded decision consumed an attempt")
	}
}

func captureControllerTestImage(t *testing.T, path, version string) ImageEvidence {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("synthetic image"), 0o700); err != nil {
		t.Fatal(err)
	}
	evidence, err := CaptureImageEvidence(path, version)
	if err != nil {
		t.Fatal(err)
	}
	return evidence
}
