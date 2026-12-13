package cli

import (
	"strings"
	"testing"
)

// Zap Z7: --restore is a foreign-host move, not a general rebind shortcut.
func TestLaunchRestoreRequiresForeignJournal(t *testing.T) {
	launchCLIFixture(t, "collab")
	err := runLaunch([]string{"--restore", "--json"})
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "foreign launch journal") {
		t.Fatalf("restore without foreign evidence: exit=%d err=%v", GetExitCode(err), err)
	}
}
