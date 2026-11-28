package cli

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
)

// Regression: #949, every seat of a downstream CLI printed a manual
// naming reminder although naming was only the default. Default naming of
// an unknown CLI is quiet; an explicit --named keeps the reminder.
func TestCoopNamedUnknownCLIIsQuietByDefault(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("AMQ_COOP_NAMED", "")
	_ = os.Unsetenv("AMQ_COOP_NAMED")
	for _, tc := range []struct {
		flagVisited  bool
		wantReminder bool
	}{{false, false}, {true, true}} {
		named, err := resolveCoopNamedEnabled(tc.flagVisited, true)
		if err != nil {
			t.Fatal(err)
		}
		_, stderr := captureOutput(t, func() error {
			_, _, err := applyCoopNamedBeforeExecAt(named, "downstream-cli", harness.Lookup(harness.Other), nil, "s1/lead", time.Now(), nil)
			return err
		})
		if got := strings.Contains(stderr, "manually"); got != tc.wantReminder {
			t.Fatalf("--named visited=%v: stderr %q, want reminder=%v", tc.flagVisited, stderr, tc.wantReminder)
		}
	}
}

// codex migrate-nfs-db is a subcommand, not a TUI prompt (audit 2026-11-10).
func TestCodexLaunchArgsTreatsMigrateNFSDBAsSubcommand(t *testing.T) {
	if _, unknown, tui := codexLaunchArgs([]string{"migrate-nfs-db"}); !unknown || tui {
		t.Fatalf("codexLaunchArgs(migrate-nfs-db) unknown=%v tui=%v, want unknown and no TUI", unknown, tui)
	}
}
