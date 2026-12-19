//go:build darwin || linux

package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeWakeSelfUpgradeCandidate(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func linkWakeSelfUpgradeCandidateOnPath(t *testing.T, root, target string) string {
	t.Helper()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(bin, "amq")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	return link
}

func replaceWakeSelfUpgradeLocator(t *testing.T, locator, target string) {
	t.Helper()
	temporary := locator + ".next"
	if err := os.Symlink(target, temporary); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(temporary, locator); err != nil {
		t.Fatal(err)
	}
}

func selfUpgradeStateForCandidate(t *testing.T, target string) wakeSelfUpgradeState {
	t.Helper()
	locator := filepath.Join(t.TempDir(), "amq")
	initial := writeWakeSelfUpgradeCandidate(t, filepath.Dir(locator), "initial")
	if err := os.Symlink(initial, locator); err != nil {
		t.Fatal(err)
	}
	probe, err := probeWakeSelfUpgradeLocator(locator)
	if err != nil {
		t.Fatal(err)
	}
	replaceWakeSelfUpgradeLocator(t, locator, target)
	return wakeSelfUpgradeState{
		Enabled:   true,
		Eligible:  true,
		Locator:   locator,
		lastProbe: probe,
	}
}

func stubWakeSelfUpgradeVersion(t *testing.T, version string) {
	t.Helper()
	previous := wakeSelfUpgradeCaptureCandidate
	wakeSelfUpgradeCaptureCandidate = func(path string) (wakeImageEvidenceV1, error) {
		return captureWakeImageEvidence(path, version)
	}
	t.Cleanup(func() { wakeSelfUpgradeCaptureCandidate = previous })
}

func TestCaptureWakeSelfUpgradeStartupStateDistinguishesPinnedAndSymlinkLocator(t *testing.T) {
	dir := t.TempDir()
	target := writeWakeSelfUpgradeCandidate(t, dir, "amq")
	running, err := captureWakeImageEvidence(target, "0.56.0")
	if err != nil {
		t.Fatal(err)
	}

	pinned := captureWakeSelfUpgradeStartupState(target, true, running)
	if pinned.Eligible || pinned.Reason == "" {
		t.Fatalf("direct image state = %#v", pinned)
	}
	locator := filepath.Join(dir, "stable-amq")
	if err := os.Symlink(target, locator); err != nil {
		t.Fatal(err)
	}
	stable := captureWakeSelfUpgradeStartupState(locator, true, running)
	if !stable.Eligible || stable.Locator != locator {
		t.Fatalf("stable symlink state = %#v", stable)
	}
}

func TestCoopWakeLaunchLocatorUsesStableLinkForDirectImage(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TMPDIR", t.TempDir())
	cellarBin := filepath.Join(root, "Cellar", "amq", "0.279.0", "bin")
	if err := os.MkdirAll(cellarBin, 0o700); err != nil {
		t.Fatal(err)
	}
	target := writeWakeSelfUpgradeCandidate(t, cellarBin, "amq")
	link := linkWakeSelfUpgradeCandidateOnPath(t, root, target)

	locator := coopWakeLaunchLocator(target)
	if locator != link {
		t.Fatalf("launch locator = %q, want stable link %q", locator, link)
	}
	running, err := captureWakeImageEvidence(target, "0.56.0")
	if err != nil {
		t.Fatal(err)
	}
	state := captureWakeSelfUpgradeStartupState(locator, true, running)
	if !state.Eligible || state.Locator != link {
		t.Fatalf("stable-link startup state = %#v", state)
	}
}

func TestCoopWakeLaunchLocatorKeepsDirectImageWhenPathDiffers(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TMPDIR", t.TempDir())
	target := writeWakeSelfUpgradeCandidate(t, root, "cellar-amq")
	other := writeWakeSelfUpgradeCandidate(t, root, "other-amq")
	linkWakeSelfUpgradeCandidateOnPath(t, root, other)

	if locator := coopWakeLaunchLocator(target); locator != target {
		t.Fatalf("launch locator = %q, want direct image %q", locator, target)
	}
}

func TestCoopWakeLaunchLocatorKeepsTemporaryDirectImage(t *testing.T) {
	root := t.TempDir()
	target := writeWakeSelfUpgradeCandidate(t, root, "amq")
	linkWakeSelfUpgradeCandidateOnPath(t, root, target)

	if locator := coopWakeLaunchLocator(target); locator != target {
		t.Fatalf("launch locator = %q, want temporary direct image %q", locator, target)
	}
}

func TestCoopWakeLaunchLocatorKeepsVersionStoreImagePinned(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("AMQ keeps its version store on Darwin")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", t.TempDir())
	storeDir := filepath.Join(home, ".amq", "state", "versions", strings.Repeat("a", 64))
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stored := writeWakeSelfUpgradeCandidate(t, storeDir, "amq")
	linkWakeSelfUpgradeCandidateOnPath(t, home, stored)

	locator := coopWakeLaunchLocator(stored)
	if locator != stored {
		t.Fatalf("launch locator = %q, want version-store image %q", locator, stored)
	}
	running, err := captureWakeImageEvidence(stored, "0.56.0")
	if err != nil {
		t.Fatal(err)
	}
	if state := captureWakeSelfUpgradeStartupState(locator, true, running); state.Eligible {
		t.Fatalf("version-store startup state = %#v, want pinned", state)
	}
}

func TestProbeWakeSelfUpgradeLocatorRevalidatesUnresolvedOwner(t *testing.T) {
	dir := t.TempDir()
	target := writeWakeSelfUpgradeCandidate(t, dir, "candidate")
	locator := filepath.Join(dir, "amq")
	if err := os.Symlink(target, locator); err != nil {
		t.Fatal(err)
	}

	previousCurrentUID := selfUpgradeCurrentUID
	previousOwnerUID := selfUpgradeFileOwnerUID
	previousEval := wakeSelfUpgradeEvalSymlinks
	selfUpgradeCurrentUID = func() (int, bool) { return 1000, true }
	selfUpgradeFileOwnerUID = func(os.FileInfo) (int, bool) { return 2000, true }
	wakeSelfUpgradeEvalSymlinks = func(string) (string, error) {
		t.Fatal("unsafe unresolved locator was followed")
		return "", nil
	}
	t.Cleanup(func() {
		selfUpgradeCurrentUID = previousCurrentUID
		selfUpgradeFileOwnerUID = previousOwnerUID
		wakeSelfUpgradeEvalSymlinks = previousEval
	})

	if _, err := probeWakeSelfUpgradeLocator(locator); err == nil || !strings.Contains(err.Error(), "owned by uid") {
		t.Fatalf("probe error=%v, want unresolved-owner refusal", err)
	}
}

func TestMaintainWakeSelfUpgradeRetriesCandidateAfterForeignRecordClears(t *testing.T) {
	fixture := newWakeRestartFixture(t)
	foreign := fixture.record
	foreign.Source = wakeRestartSourceForeign
	writeWakeCheckSelfUpgradeRestartRecord(t, fixture, foreign)

	candidate := writeWakeSelfUpgradeCandidate(t, t.TempDir(), "candidate")
	state := selfUpgradeStateForCandidate(t, candidate)
	initialProbe := state.lastProbe
	stubWakeSelfUpgradeVersion(t, "0.57.0")

	decision, err := maintainWakeSelfUpgrade(&state, fixture.agentDir, fixture.lock)
	if err != nil || decision.Action != wakeSelfUpgradeActionRestartPending {
		t.Fatalf("foreign-record decision=%#v err=%v", decision, err)
	}
	if state.lastProbe != initialProbe {
		t.Fatal("foreign restart record advanced the probe baseline")
	}
	removeWakeRestartRecordForTest(t, fixture)

	decision, err = maintainWakeSelfUpgrade(&state, fixture.agentDir, fixture.lock)
	if err != nil || decision.Action != wakeSelfUpgradeActionPending {
		t.Fatalf("cleared-record decision=%#v err=%v", decision, err)
	}
	installed := readWakeSelfUpgradeRestartRecord(t, fixture)
	installedCandidate := wakeSelfUpgradeCandidateFromEvidence(installed.Candidate)
	if installed.Source != wakeRestartSourceSelf || decision.Candidate == nil ||
		*installedCandidate != *decision.Candidate {
		t.Fatalf("published record=%#v decision=%#v", installed, decision)
	}
}

func TestWakeSelfUpgradeDisabledByEnv(t *testing.T) {
	for _, value := range []string{"1", "true", "yes", "on"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv(envWakeNoSelfUpgrade, value)
			if !wakeSelfUpgradeDisabledByEnv() {
				t.Fatalf("%q did not disable self-upgrade", value)
			}
		})
	}
}
