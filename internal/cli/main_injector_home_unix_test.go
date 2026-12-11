//go:build darwin || linux

package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func injectorFixtureHomeParent(realHome, sourceDir string) string {
	if err := validateWakeTargetParentDirs("test home", filepath.Join(realHome, "inject-via")); err == nil {
		return realHome
	}
	if err := validateWakeTargetParentDirs("test source tree", filepath.Join(sourceDir, "inject-via")); err == nil {
		return sourceDir
	}
	// Unrelated package tests must still run. Only fixtures that execute an
	// external injector skip when no trusted parent exists.
	return realHome
}

func requireInjectViaFixtureHome(t *testing.T) {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("resolve external injector fixture home: %v", err)
	}
	if err := validateWakeTargetParentDirs("test home", filepath.Join(home, "inject-via")); err != nil {
		t.Skipf("external injector fixture has no trusted parent: %v", err)
	}
}

func TestInjectorFixtureHomeParentSelection(t *testing.T) {
	t.Run("secure home stays unchanged", func(t *testing.T) {
		if err := validateWakeTargetParentDirs("test source tree", filepath.Join(cliTestPackageDir, "inject-via")); err != nil {
			t.Skip("test source tree is not a trusted parent")
		}
		if got := injectorFixtureHomeParent(cliTestPackageDir, t.TempDir()); got != cliTestPackageDir {
			t.Fatalf("home parent = %q, want %q", got, cliTestPackageDir)
		}
	})
	t.Run("insecure home uses secure source tree", func(t *testing.T) {
		if err := validateWakeTargetParentDirs("test source tree", filepath.Join(cliTestPackageDir, "inject-via")); err != nil {
			t.Skip("test source tree is not a trusted parent")
		}
		if got := injectorFixtureHomeParent("/tmp", cliTestPackageDir); got != cliTestPackageDir {
			t.Fatalf("home parent = %q, want source tree %q", got, cliTestPackageDir)
		}
	})
	t.Run("no secure parent preserves unrelated tests", func(t *testing.T) {
		if got := injectorFixtureHomeParent("/tmp", "/tmp"); got != "/tmp" {
			t.Fatalf("home parent = %q, want original home", got)
		}
	})
}

func TestTestHomeCanHostExternalInjectorFixture(t *testing.T) {
	requireInjectViaFixtureHome(t)
}
