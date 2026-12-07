//go:build darwin

package selfupgrade

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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
		fmt.Fprint(os.Stdout, "survived\n")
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
