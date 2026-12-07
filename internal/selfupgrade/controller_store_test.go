//go:build darwin

package selfupgrade

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Review finding: a normal stored keepalive must survive its installed
// locator disappearing during a package-manager replacement. Running this
// probe from the copied test executable makes both InStore and InstalledImage
// production behavior real rather than substituting another executable seam.
func TestControllerExplicitLocatorUsesAmbientImageWhenStoreCopySurvivesLocator(t *testing.T) {
	const helperEnv = "AMQ_CONTROLLER_STORE_COPY_HELPER"
	if locator := os.Getenv(helperEnv); locator != "" {
		controller := NewController(Config{
			ProcessKey: "keepalive", BinaryName: "amq-keepalive",
			RunningVersion: "1.0.0", Locator: locator,
			StateDir: t.TempDir(),
		})
		status := controller.Status()
		if !status.Eligible || status.State == StateUnavailable {
			t.Fatalf("store controller with matching ambient installed image = %#v", status)
		}
		return
	}
	t.Setenv(EnvInstalledImage, "")
	contents, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(contents)
	home := t.TempDir()
	running := filepath.Join(home, ".amq", "state", "versions", hex.EncodeToString(digest[:]), "amq-keepalive")
	if err := os.MkdirAll(filepath.Dir(running), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(running, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.Write(contents); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	locator := filepath.Join(t.TempDir(), "amq-keepalive")
	cmd := exec.Command(running, "-test.run=^TestControllerExplicitLocatorUsesAmbientImageWhenStoreCopySurvivesLocator$")
	cmd.Env = append(os.Environ(), helperEnv+"="+locator, EnvInstalledImage+"="+locator, "HOME="+home)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("stored running image with removed installed locator: %v\n%s", err, output)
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
