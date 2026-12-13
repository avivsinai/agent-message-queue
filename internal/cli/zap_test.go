//go:build unix

package cli

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestZapExecsCompanionBesideAMQWithArgumentsUnchanged(t *testing.T) {
	dir := t.TempDir()
	companion := filepath.Join(dir, "amq-zap")
	if err := os.WriteFile(companion, []byte("companion"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	oldExecutable, oldLookPath, oldExec := zapExecutable, zapLookPath, zapExecProcess
	zapExecutable = func() (string, error) { return filepath.Join(dir, "amq"), nil }
	zapLookPath = oldLookPath
	var path string
	var argv []string
	zapExecProcess = func(gotPath string, gotArgv []string, env []string) error {
		path, argv = gotPath, gotArgv
		return nil
	}
	t.Cleanup(func() { zapExecutable, zapLookPath, zapExecProcess = oldExecutable, oldLookPath, oldExec })
	if err := Run([]string{"zap", "--help", "--literal", "--no-update-check"}, "dev"); err != nil {
		t.Fatal(err)
	}
	if path != companion || !slices.Equal(argv, []string{"amq-zap", "--help", "--literal", "--no-update-check"}) {
		t.Fatalf("path=%q argv=%q", path, argv)
	}
}

func TestZapMissingCompanionNamesInstallation(t *testing.T) {
	dir := t.TempDir()
	oldExecutable, oldLookPath := zapExecutable, zapLookPath
	zapExecutable = func() (string, error) { return filepath.Join(dir, "amq"), nil }
	zapLookPath = oldLookPath
	t.Cleanup(func() { zapExecutable, zapLookPath = oldExecutable, oldLookPath })
	t.Setenv("PATH", t.TempDir())
	err := runZap([]string{"status"})
	if GetExitCode(err) != ExitActionRequired || err.Error() != "COMPANION_MISSING: amq-zap not found next to amq or on PATH; install it with amq (see INSTALL.md)" {
		t.Fatalf("err=%v code=%d", err, GetExitCode(err))
	}
}
