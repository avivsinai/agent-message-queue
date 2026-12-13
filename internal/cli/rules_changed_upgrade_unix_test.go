//go:build unix

package cli

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/update"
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
	t.Setenv(envMe, "guest")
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

	if _, stderr, err := captureEnvOutput(t, func() error { return runUpgrade(nil, "dev") }); err != nil || stderr != "" {
		t.Fatalf("upgrade: stderr=%q err=%v", stderr, err)
	}
	assertUpgradeRulesNotices(t, root, sessionRoot)

	// The already-current branch runs the same notifier. Per-seat records
	// suppress a second batch even though no binary is replaced this time.
	if _, stderr, err := captureEnvOutput(t, func() error { return runUpgrade(nil, "v1.4.0") }); err != nil || stderr != "" {
		t.Fatalf("second upgrade check: stderr=%q err=%v", stderr, err)
	}
	assertUpgradeRulesNotices(t, root, sessionRoot)
}

type managedUpgradeRulesFixture struct {
	root            string
	newCellar       string
	upgradedVersion string
	readVersionErr  error
}

func TestRunUpgradeHomebrewRereadsMovedBinaryForRulesNotice(t *testing.T) {
	fixture := newManagedUpgradeRulesFixture(t)
	_, stderr, err := captureEnvOutput(t, func() error { return runUpgrade([]string{"-y"}, "v1.3.0") })
	if err != nil {
		t.Fatalf("managed upgrade: %v", err)
	}
	if stderr != "" {
		t.Fatalf("stderr = %q, want none", stderr)
	}
	messages := rulesChangeInboxMessages(t, fixture.root, "coder")
	if len(messages) != 1 || messages[0].Header.Context["rules_version"] != "v1.4.0" {
		t.Fatalf("managed upgrade notices = %+v, want one v1.4.0 notice", messages)
	}
}

func TestRunUpgradeHomebrewSameVersionSeedsWithoutNotice(t *testing.T) {
	fixture := newManagedUpgradeRulesFixture(t)
	fixture.upgradedVersion = "v1.3.0"
	_, stderr, err := captureEnvOutput(t, func() error { return runUpgrade([]string{"-y"}, "v1.3.0") })
	if err != nil || stderr != "" {
		t.Fatalf("same-version managed upgrade: stderr=%q err=%v", stderr, err)
	}
	if got := len(rulesChangeInboxMessages(t, fixture.root, "coder")); got != 0 {
		t.Fatalf("same-version managed upgrade delivered %d notices, want none", got)
	}
	state, recorded, err := readRulesChangeState(fixture.root, "coder")
	if err != nil || !recorded || state.Version != "v1.3.0" {
		t.Fatalf("same-version baseline = %+v, recorded=%t, err=%v", state, recorded, err)
	}
}

func TestRunUpgradeHomebrewUnreadableVersionRetriesLater(t *testing.T) {
	fixture := newManagedUpgradeRulesFixture(t)
	fixture.readVersionErr = errors.New("new Cellar path is unreadable")
	_, stderr, err := captureEnvOutput(t, func() error { return runUpgrade([]string{"-y"}, "v1.3.0") })
	if err != nil {
		t.Fatalf("managed upgrade: %v", err)
	}
	if got := strings.Count(stderr, "warning: rules-change notices:"); got != 1 ||
		!strings.Contains(stderr, update.CanonicalPath(fixture.newCellar)) || !strings.Contains(stderr, fixture.readVersionErr.Error()) {
		t.Fatalf("stderr = %q, want one warning with the new path and read error", stderr)
	}
	if got := len(rulesChangeInboxMessages(t, fixture.root, "coder")); got != 0 {
		t.Fatalf("unreadable version delivered %d notices, want none", got)
	}
	if _, err := os.Stat(filepath.Join(fsq.AgentBase(fixture.root, "coder"), rulesChangeStateFile)); !os.IsNotExist(err) {
		t.Fatalf("unreadable version left a notified record: %v", err)
	}

	if err := notifyRulesChangedAfterUpgrade("v1.4.0", true); err != nil {
		t.Fatalf("later check: %v", err)
	}
	if got := len(rulesChangeInboxMessages(t, fixture.root, "coder")); got != 1 {
		t.Fatalf("later check delivered %d notices, want one", got)
	}
}

func newManagedUpgradeRulesFixture(t *testing.T) *managedUpgradeRulesFixture {
	t.Helper()
	clearSendMailboxTestEnv(t)
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	fixture := &managedUpgradeRulesFixture{root: initializedSendMailboxRoot(t, "coder"), upgradedVersion: "v1.4.0"}
	t.Setenv(envRoot, fixture.root)
	if err := presence.Write(fixture.root, presence.New("coder", "active", "", time.Now())); err != nil {
		t.Fatal(err)
	}

	prefix := t.TempDir()
	bin := filepath.Join(prefix, "bin", "amq")
	oldCellar := filepath.Join(prefix, "Cellar", "amq", "1.3.0", "bin", "amq")
	fixture.newCellar = filepath.Join(prefix, "Cellar", "amq", "1.4.0", "bin", "amq")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(oldCellar), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldCellar, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(oldCellar, bin); err != nil {
		t.Fatal(err)
	}

	oldExecutable := executablePathForUpgrade
	executablePathForUpgrade = func() (string, string, error) { return bin, oldCellar, nil }
	t.Cleanup(func() { executablePathForUpgrade = oldExecutable })
	oldClassify := classifyInstallForUpgrade
	classifyInstallForUpgrade = func(string, string) update.InstallKind { return update.InstallHomebrew }
	t.Cleanup(func() { classifyInstallForUpgrade = oldClassify })
	brew := filepath.Join(prefix, "bin", "brew")
	if err := os.WriteFile(brew, []byte("brew"), 0o755); err != nil {
		t.Fatal(err)
	}
	externalBrew := filepath.Join(t.TempDir(), "brew")
	if err := os.Symlink(brew, externalBrew); err != nil {
		t.Fatal(err)
	}
	oldInstallations := detectHomebrewInstallationsForUpgrade
	detectHomebrewInstallationsForUpgrade = func() []homebrewInstallation {
		return []homebrewInstallation{{prefix: prefix, executable: externalBrew}}
	}
	t.Cleanup(func() { detectHomebrewInstallationsForUpgrade = oldInstallations })
	oldBrewExists := homebrewBrewExistsForUpgrade
	homebrewBrewExistsForUpgrade = func(string) bool { return true }
	t.Cleanup(func() { homebrewBrewExistsForUpgrade = oldBrewExists })
	oldProbe := runBrewPrefixForHomebrewUpgrade
	runBrewPrefixForHomebrewUpgrade = func(_ context.Context, path string) ([]byte, error) {
		if update.CanonicalPath(path) == update.CanonicalPath(externalBrew) {
			return []byte(prefix + "\n"), nil
		}
		return nil, errors.New("unexpected Homebrew manager probe")
	}
	t.Cleanup(func() { runBrewPrefixForHomebrewUpgrade = oldProbe })

	delegateCalls := 0
	oldDelegate := runDelegateForUpgrade
	runDelegateForUpgrade = func([]string) error {
		delegateCalls++
		if delegateCalls == 2 {
			if err := os.Remove(oldCellar); err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(fixture.newCellar), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(fixture.newCellar, []byte("new"), 0o755); err != nil {
				return err
			}
			if err := os.Remove(bin); err != nil {
				return err
			}
			if err := os.Symlink(fixture.newCellar, bin); err != nil {
				return err
			}
		}
		return nil
	}
	t.Cleanup(func() { runDelegateForUpgrade = oldDelegate })
	oldReadVersion := readEmbeddedVersionForUpgrade
	readEmbeddedVersionForUpgrade = func(path string) (string, error) {
		if fixture.readVersionErr != nil {
			return "", fixture.readVersionErr
		}
		if update.CanonicalPath(path) == update.CanonicalPath(fixture.newCellar) {
			return fixture.upgradedVersion, nil
		}
		return "", errors.New("old Cellar path was removed")
	}
	t.Cleanup(func() { readEmbeddedVersionForUpgrade = oldReadVersion })
	return fixture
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
