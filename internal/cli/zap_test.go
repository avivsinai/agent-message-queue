//go:build unix

package cli

import (
	"testing"
)

func TestZapMissingCompanionNamesInstallation(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	err := runZap([]string{"status"})
	if GetExitCode(err) != ExitActionRequired || err.Error() != "COMPANION_MISSING: amq-zap not found next to amq or on PATH; install it with amq (see INSTALL.md)" {
		t.Fatalf("err=%v code=%d", err, GetExitCode(err))
	}
}
