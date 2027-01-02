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
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func TestBoardResumeGrantMatchesRealResumeDigest(t *testing.T) {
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

	cfg, present, err := loadProjectLaunchConfigAt(fixture.project)
	if err != nil || !present {
		t.Fatalf("declaration = %t, %v", present, err)
	}
	participants := make([]launchapi.ParticipantV1, 0, len(cfg.Agents))
	for _, agent := range cfg.Agents {
		participants = append(participants, launchapi.ParticipantV1{
			Handle: agent.Handle, Runnable: true, Executable: agent.Command[0], Args: agent.Command[1:],
			Cwd:          &launchapi.WorkingDirectoryV1{Kind: launchapi.WorkingDirectoryRelative, Path: "."},
			ResumePolicy: launchapi.ResumePolicyFresh, OnLive: launchapi.OnLiveRefuse,
			Execution: &launchapi.ExecutionOptionsV1{Wake: launchapi.WakeOptionsV1{Mode: launchapi.WakeEnabled}},
		})
	}
	request := launchapi.PrepareRequestV1{
		RequestVersion: launchapi.RequestVersionV1,
		Target:         launchapi.TargetV1{ProjectRoot: fixture.project, SessionRoot: fixture.sessionRoot, Session: "collab"},
		Launcher:       launch.LauncherCommands, RecoverExitedSeats: cfg.RecoverExitedSeats, AMQExecutable: amqPath,
		Intent: launchapi.LaunchIntentV1{IntentVersion: launchapi.IntentVersionV1, Participants: participants},
	}
	prepared, err := launchapi.Prepare(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	applyPath := writeApplyRequestE2E(t, request, prepared)
	raw, err := os.ReadFile(applyPath)
	if err != nil {
		t.Fatal(err)
	}
	var applyRequest launchapi.ApplyRequestV1
	if err := json.Unmarshal(raw, &applyRequest); err != nil {
		t.Fatal(err)
	}
	applied, err := launchapi.Apply(t.Context(), applyRequest)
	if err != nil || applied.PlanDigest == "" || len(applied.Commands) != 1 {
		t.Fatalf("approved Apply = %+v, %v", applied, err)
	}
	stateDir, err := launchStateDir()
	if err != nil {
		t.Fatal(err)
	}
	store, err := launch.OpenSessionTrustStore(stateDir, fixture.project, "", fixture.sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	grantPath := filepath.Join(filepath.Dir(store.Path()), "resume-grant.json")
	if _, err := os.Stat(grantPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("plain Apply wrote a grant: %v", err)
	}

	grant := launch.ResumeGrant{
		Session: "collab", ActionID: "A-01234567-89abcdefabcd", SignedDigest: strings.Repeat("b", 64),
		CredentialID: "credential-one", KeyFingerprint: strings.Repeat("c", 64), CreatedAt: time.Now().UTC(),
		Assertion: launch.SavedAssertion{Option: "Approve", Challenge: "AQID", Nonce: strings.Repeat("e", 64), Origin: "http://localhost:1234", ClientData: "BAUG", Authenticator: "BwgJ", Signature: "CgsM"},
	}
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
	declaration, err := os.ReadFile(filepath.Join(fixture.project, ".amq", "launch.json"))
	if err != nil {
		t.Fatal(err)
	}
	expectedDeclarationDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(declaration))
	if err := launch.WriteResumeGrant(t.Context(), grant, fixture.project, fixture.sessionRoot, expectedDeclarationDigest, run); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(grantPath)
	if err != nil {
		t.Fatal(err)
	}
	var saved launch.ResumeGrant
	if err := json.Unmarshal(raw, &saved); err != nil || saved.CurrentDigest == "" {
		t.Fatalf("saved grant = %+v, %v", saved, err)
	}
	raw, err = os.ReadFile(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	var trust launch.TrustRecord
	if err := json.Unmarshal(raw, &trust); err != nil {
		t.Fatal(err)
	}
	if saved.CurrentDigest == trust.SemanticDigest {
		t.Fatalf("grant copied Apply exact digest %s instead of the resume current digest", saved.CurrentDigest)
	}

	markResumeTestConversationReady(t, fixture.project)
	t.Setenv(sessionguard.ClaudeSessionEnv, "coordinator-agent")
	resume := func() launch.ReconcileResult {
		stdout, _, _ := captureEnvOutput(t, func() error {
			return runLaunch([]string{"--session", "collab", "--resume-only", "--dry-run", "--json"})
		})
		var result launch.ReconcileResult
		if err := json.Unmarshal([]byte(stdout), &result); err != nil || result.SemanticDigest == "" {
			t.Fatalf("resume dry-run = %s, %v", stdout, err)
		}
		declaration, err := os.ReadFile(filepath.Join(fixture.project, ".amq", "launch.json"))
		if err != nil {
			t.Fatal(err)
		}
		if want := fmt.Sprintf("sha256:%x", sha256.Sum256(declaration)); result.DeclarationDigest != want {
			t.Fatalf("declaration digest = %q, want %q", result.DeclarationDigest, want)
		}
		return result
	}
	if result := resume(); result.SemanticDigest != saved.CurrentDigest {
		t.Fatalf("resume current = %s, grant = %s", result.SemanticDigest, saved.CurrentDigest)
	}
	cfg.Agents[0].Command = append(cfg.Agents[0].Command, "--model", "changed")
	writeResumeTestConfig(t, fixture.project, cfg)
	if result := resume(); result.SemanticDigest == saved.CurrentDigest {
		t.Fatal("changed declaration kept the approved resume digest")
	}

	t.Run("fresh launch with unavailable passkey home", func(t *testing.T) {
		previousStateDir := launchStateDir
		launchStateDir = func() (string, error) {
			if err := os.Unsetenv("HOME"); err != nil {
				return "", err
			}
			return filepath.Join(fixture.state, "amq"), nil
		}
		t.Cleanup(func() { launchStateDir = previousStateDir })
		stdout, stderr, runErr := captureEnvOutput(t, func() error {
			return runLaunch([]string{"--session", "collab", "--dry-run", "--json"})
		})
		var result launch.ReconcileResult
		if err := json.Unmarshal([]byte(stdout), &result); err != nil || result.Reason != "untrusted_config_digest" {
			t.Fatalf("fresh launch = %s, %v, stderr=%q, run error=%v", stdout, err, stderr, runErr)
		}
	})
}
