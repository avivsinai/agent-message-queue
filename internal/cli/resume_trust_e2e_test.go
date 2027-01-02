//go:build !windows

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

func TestApprovedResumeTrustMatchesRealResumeDigest(t *testing.T) {
	fixture := newPublicLaunchE2EFixture(t, t.TempDir(), launch.LauncherCommands)
	t.Chdir(fixture.project)
	t.Setenv("HOME", fixture.home)
	t.Setenv("XDG_STATE_HOME", fixture.state)
	for _, key := range []string{envRoot, envBaseRoot, envRootID, envBaseRootID, envSession, envGlobalRoot, envMe} {
		setOptionalEnv(t, key, "", false)
	}
	for _, key := range sessionguard.AgentSessionMarkers() {
		setOptionalEnv(t, key, "", false)
	}
	providerBin := t.TempDir()
	if err := os.Symlink(fixture.provider, filepath.Join(providerBin, "claude")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", providerBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	provider, err := exec.LookPath("claude")
	if err != nil || provider != filepath.Join(providerBin, "claude") {
		t.Fatalf("test provider = %q, %v", provider, err)
	}

	amqPath, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	oldStateDir, oldAMQPath := launchStateDir, launchAMQPath
	oldAdapters, oldBackends := launchAdapters, launchBackends
	oldHostname, oldHostIdentity := launchHostname, launchHostIdentity
	oldTerminal := launchIsTerminal
	t.Cleanup(func() {
		launchStateDir, launchAMQPath = oldStateDir, oldAMQPath
		launchAdapters, launchBackends = oldAdapters, oldBackends
		launchHostname, launchHostIdentity = oldHostname, oldHostIdentity
		launchIsTerminal = oldTerminal
	})
	launchStateDir = launch.DefaultLaunchStateDir
	launchAMQPath = func() string { return amqPath }
	launchAdapters = defaultLaunchAdapters
	launchBackends = launch.DefaultBackends
	launchHostname = os.Hostname
	launchHostIdentity = launch.RequestHostIdentity
	launchIsTerminal = func() bool { return false }

	dryRun := func(args ...string) (launch.ReconcileResult, error) {
		t.Helper()
		stdout, _, runErr := captureEnvOutput(t, func() error { return runLaunch(args) })
		var result launch.ReconcileResult
		if err := json.Unmarshal([]byte(stdout), &result); err != nil || result.SemanticDigest == "" {
			t.Fatalf("dry-run = %s, %v", stdout, err)
		}
		return result, runErr
	}
	initial, _ := dryRun("--session", "collab", "--dry-run", "--json")
	if initial.Reason != "untrusted_config_digest" {
		t.Fatalf("initial launch did not require trust: %+v", initial)
	}
	stateDir, err := launchStateDir()
	if err != nil {
		t.Fatal(err)
	}
	store, err := launch.OpenSessionTrustStore(stateDir, fixture.project, "", fixture.sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.LoadForDigest(initial.SemanticDigest); err != nil || found {
		t.Fatalf("initial trust found = %t, %v", found, err)
	}

	declaration, err := os.ReadFile(filepath.Join(fixture.project, ".amq", "launch.json"))
	if err != nil {
		t.Fatal(err)
	}
	expectedDeclarationDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(declaration))
	run := func(_ context.Context, dir string, argv []string) ([]byte, error) {
		if dir != fixture.project {
			t.Fatalf("writer cwd = %q", dir)
		}
		if len(argv) < 2 || argv[0] != "amq" || argv[1] != "launch" {
			t.Fatalf("writer argv = %v", argv)
		}
		stdout, _, runErr := captureEnvOutput(t, func() error { return runLaunch(argv[2:]) })
		return []byte(stdout), runErr
	}
	if err := launch.SaveApprovedResumeTrust(t.Context(), fixture.project, fixture.sessionRoot, "collab", expectedDeclarationDigest, nil, run); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.LoadForDigest(initial.SemanticDigest); err != nil || !found {
		t.Fatalf("approved trust found = %t, %v", found, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(store.Path()), "resume-grant.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ordinary approval wrote a resume grant: %v", err)
	}

	markResumeTestConversationReady(t, fixture.project)
	t.Setenv(sessionguard.ClaudeSessionEnv, "coordinator-agent")
	resumed, resumeErr := dryRun("--session", "collab", "--resume-only", "--dry-run", "--json")
	if resumeErr != nil || resumed.Outcome != "would_create" || resumed.Reason != "" || resumed.SemanticDigest != initial.SemanticDigest {
		t.Fatalf("unchanged resume = %+v, error = %v, initial digest %s", resumed, resumeErr, initial.SemanticDigest)
	}
	if resumed.DeclarationDigest != expectedDeclarationDigest {
		t.Fatalf("resume declaration digest = %q, want %q", resumed.DeclarationDigest, expectedDeclarationDigest)
	}

	cfg, present, err := loadProjectLaunchConfigAt(fixture.project)
	if err != nil || !present {
		t.Fatalf("declaration = %t, %v", present, err)
	}
	cfg.Agents[0].Command = append(cfg.Agents[0].Command, "--model", "changed")
	writeResumeTestConfig(t, fixture.project, cfg)
	changed, _ := dryRun("--session", "collab", "--resume-only", "--dry-run", "--json")
	if changed.SemanticDigest == initial.SemanticDigest || changed.Reason != "untrusted_config_digest" {
		t.Fatalf("changed resume = %+v, initial digest %s", changed, initial.SemanticDigest)
	}
}
