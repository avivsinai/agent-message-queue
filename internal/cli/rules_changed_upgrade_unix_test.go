//go:build unix

package cli

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

// The real upgrade path must deliver the role's steps to each live seat and
// suppress the whole batch on the next upgrade check for the same version.
func TestRunUpgradeNotifiesLiveSeatsOnce(t *testing.T) {
	clearSendMailboxTestEnv(t)
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	root := initializedSendMailboxRoot(t, "lead", "coder", "reviewer", "idle")
	sessionRoot := filepath.Join(root, "collab")
	if err := fsq.EnsureAgentDirs(sessionRoot, "guest"); err != nil {
		t.Fatal(err)
	}
	pinSendSessionForTest(t, root, sessionRoot, "collab")
	writeRulesChangeIdentity(t, sessionRoot, "guest", "coder")
	if err := presence.Write(sessionRoot, presence.New("guest", "active", "", time.Now())); err != nil {
		t.Fatal(err)
	}
	for _, seat := range []string{"lead", "coder", "reviewer", "idle"} {
		writeRulesChangeIdentity(t, root, seat, seat)
		at := time.Now()
		if seat == "idle" {
			at = at.Add(-20 * time.Minute)
		}
		if err := presence.Write(root, presence.New(seat, "active", "", at)); err != nil {
			t.Fatal(err)
		}
	}

	bin := filepath.Join(t.TempDir(), "amq")
	if err := os.WriteFile(bin, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldExecutablePath := executablePathForUpgrade
	executablePathForUpgrade = func() (string, string, error) { return bin, bin, nil }
	t.Cleanup(func() { executablePathForUpgrade = oldExecutablePath })
	oldDetect := detectHomebrewInstallationsForUpgrade
	detectHomebrewInstallationsForUpgrade = func() []homebrewInstallation { return nil }
	t.Cleanup(func() { detectHomebrewInstallationsForUpgrade = oldDetect })
	oldFetch := fetchLatestTagForUpgrade
	fetchLatestTagForUpgrade = func(context.Context, *http.Client) (string, error) { return "v1.4.0", nil }
	t.Cleanup(func() { fetchLatestTagForUpgrade = oldFetch })
	stubUpgradeNetwork(t)

	if _, _, err := captureEnvOutput(t, func() error { return runUpgrade(nil, "dev") }); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	assertUpgradeRulesNotices(t, root, sessionRoot)

	// The already-current branch runs the same notifier. Per-seat records
	// suppress a second batch even though no binary is replaced this time.
	if _, _, err := captureEnvOutput(t, func() error { return runUpgrade(nil, "v1.4.0") }); err != nil {
		t.Fatalf("second upgrade check: %v", err)
	}
	assertUpgradeRulesNotices(t, root, sessionRoot)
}

func assertUpgradeRulesNotices(t *testing.T, root, sessionRoot string) {
	t.Helper()
	for _, seat := range []string{"lead", "coder", "reviewer"} {
		messages := rulesChangeInboxMessages(t, root, seat)
		if len(messages) != 1 {
			t.Fatalf("%s inbox has %d notices, want one", seat, len(messages))
		}
		header := messages[0].Header
		if header.Kind != format.KindStatus || header.Notify != format.NotifyPassive || header.Priority != format.PriorityLow {
			t.Fatalf("%s notice header = %+v", seat, header)
		}
		if header.Context["rules_version"] != "v1.4.0" {
			t.Fatalf("%s notice context = %+v", seat, header.Context)
		}
		wantSkill := "amq-" + seat
		if seat == "coder" {
			wantSkill = "amq-builder"
		}
		if !strings.Contains(messages[0].Body, wantSkill) {
			t.Fatalf("%s steps = %q, want %s", seat, messages[0].Body, wantSkill)
		}
	}
	if got := len(rulesChangeInboxMessages(t, root, "idle")); got != 0 {
		t.Fatalf("stale seat received %d notices, want none", got)
	}
	guest := rulesChangeInboxMessages(t, sessionRoot, "guest")
	if len(guest) != 1 || !strings.Contains(guest[0].Body, "amq-builder") {
		t.Fatalf("pinned session notices = %+v, want one builder notice", guest)
	}
}
