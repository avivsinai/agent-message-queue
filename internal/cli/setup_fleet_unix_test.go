//go:build darwin || linux

package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// Pre-merge review of the saved-fleet change: a relative fleet path was
// cleaned as text before the file system resolved a symbolic link, so
// link/../pair.json read ./pair.json instead of the file beside the link's
// target.
func TestSetupFleetPathResolvesSymbolicLinkBeforeParent(t *testing.T) {
	project, fleetPath := setupFleetFixture(t)
	if err := os.Mkdir(filepath.Join(filepath.Dir(fleetPath), "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("fleets", "sub"), "link"); err != nil {
		t.Fatal(err)
	}
	if output, err := captureEnvStdout(t, func() error {
		return runSetup([]string{"-y", "--project-root", project, "--fleet", "link/../pair.json"})
	}); err != nil {
		t.Fatalf("setup --fleet link/../pair.json: %v\n%s", err, output)
	}
	assertSetupWroteFleet(t, project, fleetPath)
}
