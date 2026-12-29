package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestLaunchDryRunDoesNotWriteOrCreate(t *testing.T) {
	project, state := launchCLIFixture(t, "collab")
	root := filepath.Join(project, defaultCoopRoot, "collab")
	configPath := filepath.Join(project, setupConfigPath)
	declaration, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	rootBefore := snapshotLaunchTree(t, root)
	stateBefore := snapshotLaunchTree(t, state)
	stdout, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--dry-run", "--json"})
	})
	var result launch.ReconcileResult
	if GetExitCode(runErr) != ExitActionRequired || json.Unmarshal([]byte(stdout), &result) != nil ||
		result.Reason != "untrusted_config_digest" || result.Plan == nil || len(result.Plan.Agents) != 1 {
		t.Fatalf("dry-run result: %v, %s", runErr, stdout)
	}
	agent := result.Plan.Agents[0]
	if len(agent.Argv) != 2 || agent.Argv[0] != "/usr/bin/true" || agent.ConversationID != agent.LaunchNonce {
		t.Fatalf("dry-run plan agent = %#v", agent)
	}
	if got := snapshotLaunchTree(t, root); !reflect.DeepEqual(got, rootBefore) {
		t.Fatalf("session state changed: before=%v after=%v", rootBefore, got)
	}
	if got := snapshotLaunchTree(t, state); !reflect.DeepEqual(got, stateBefore) {
		t.Fatalf("trust state changed: before=%v after=%v", stateBefore, got)
	}
	after, err := os.ReadFile(configPath)
	if err != nil || string(after) != string(declaration) {
		t.Fatalf("launch declaration changed: %v", err)
	}
	projectRoot, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	sessionRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	trustStore, err := launch.OpenSessionTrustStore(state, projectRoot, "", sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := trustStore.Replace(launch.TrustRecord{SemanticDigest: result.SemanticDigest}); err != nil {
		t.Fatal(err)
	}
	stateBefore = snapshotLaunchTree(t, state)

	trustedStdout, _, trustedErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--dry-run", "--json"})
	})
	var trusted launch.ReconcileResult
	if trustedErr != nil || json.Unmarshal([]byte(trustedStdout), &trusted) != nil ||
		trusted.AggregateCode != ExitSuccess || trusted.Outcome != launch.OutcomeWouldCreate || trusted.Plan == nil {
		t.Fatalf("trusted dry-run result: %v, %s", trustedErr, trustedStdout)
	}
	if got := snapshotLaunchTree(t, root); !reflect.DeepEqual(got, rootBefore) {
		t.Fatalf("trusted dry-run changed session state: before=%v after=%v", rootBefore, got)
	}
	if got := snapshotLaunchTree(t, state); !reflect.DeepEqual(got, stateBefore) {
		t.Fatalf("trusted dry-run changed trust state: before=%v after=%v", stateBefore, got)
	}

	textStdout, _, textErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--dry-run"})
	})
	if textErr != nil || !strings.Contains(textStdout, "Launch plan (dry-run,") ||
		!strings.Contains(textStdout, `"/usr/bin/true"`) {
		t.Fatalf("text dry-run omitted the plan: %v, %s", textErr, textStdout)
	}
}

func TestSessionResumeDryRunDoesNotWriteOrCreate(t *testing.T) {
	project, state := launchCLIFixture(t, "collab")
	root := filepath.Join(project, defaultCoopRoot, "collab")
	const nativeID = "11111111-1111-4111-8111-111111111111"
	rootIdentity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, rootIdentity)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := launch.AcquireLease(deliveryRoot, nativeID)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	record := launch.ConversationRecord{
		Version: launch.ConversationVersion, Handle: "claude", State: launch.CaptureReady, LaunchNonce: nativeID,
		Identity: launch.ConversationIdentity{Provider: launch.ClaudeProvider, ID: nativeID},
		ExecutionEvidence: &launch.ConversationExecutionEvidence{
			Backend: "commands", Profile: launch.CommandsProfile().Identity(), Outcome: launch.OutcomeCreated, LaunchNonce: nativeID, ConversationID: nativeID,
		},
	}
	if err := launch.WriteConversation(deliveryRoot, lease, record); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if err := deliveryRoot.Close(); err != nil {
		t.Fatal(err)
	}
	untrustedStdout, _, untrustedErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--resume-only", "--dry-run", "--json"})
	})
	if GetExitCode(untrustedErr) != ExitActionRequired {
		t.Fatalf("prepare session resume trust: %v", untrustedErr)
	}
	var untrusted launch.ReconcileResult
	if err := json.Unmarshal([]byte(untrustedStdout), &untrusted); err != nil {
		t.Fatal(err)
	}
	projectRoot, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	sessionRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	trustStore, err := launch.OpenSessionTrustStore(state, projectRoot, "", sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := trustStore.Replace(launch.TrustRecord{SemanticDigest: untrusted.SemanticDigest}); err != nil {
		t.Fatal(err)
	}
	rootBefore := snapshotLaunchTree(t, root)
	stateBefore := snapshotLaunchTree(t, state)
	stdout, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--resume-only", "--dry-run", "--json"})
	})
	var result launch.ReconcileResult
	if runErr != nil || json.Unmarshal([]byte(stdout), &result) != nil ||
		result.AggregateCode != ExitSuccess || result.Outcome != launch.OutcomeWouldCreate || result.Plan == nil {
		t.Fatalf("session resume dry-run: %v, %s", runErr, stdout)
	}
	if after := snapshotLaunchTree(t, root); !reflect.DeepEqual(after, rootBefore) {
		t.Fatalf("session resume changed session state: before=%v after=%v", rootBefore, after)
	}
	if after := snapshotLaunchTree(t, state); !reflect.DeepEqual(after, stateBefore) {
		t.Fatalf("session resume changed trust state: before=%v after=%v", stateBefore, after)
	}
}

func TestLaunchDryRunRefusesPublicIntentMode(t *testing.T) {
	launchCLIFixture(t, "collab")
	err := runLaunch([]string{"--dry-run", "--plan", "intent.json"})
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "--dry-run uses the committed launch declaration") {
		t.Fatalf("mixed mode error = %v", err)
	}
}

// --iterm-tab is refused, not ignored, where the command already shows that
// no tab can open.
func TestLaunchITermTabRefusesRunsWithoutATab(t *testing.T) {
	isTerminal := launchIsTerminal
	t.Cleanup(func() { launchIsTerminal = isTerminal })
	launchCLIFixture(t, "collab")
	for _, tt := range []struct {
		args       []string
		tmux, want string
		terminal   bool
	}{
		{args: []string{"--dry-run"}, want: "--iterm-tab does not take --dry-run, --plan, --prepare"},
		{args: []string{"--prepare", "--plan", "intent.json", "--json"}, want: "--iterm-tab does not take --dry-run, --plan, --prepare"},
		{args: []string{"--launcher", "ghostty", "--json"}, want: "--iterm-tab works only with the tmux launcher, not --launcher ghostty"},
		{args: []string{"--launcher", " ", "--json"}, want: "--launcher must not be blank"},
		{args: []string{"--json"}, tmux: "/tmp/tmux-501/default,1,0", want: "--iterm-tab does not run inside tmux"},
		{terminal: true, want: "--iterm-tab does not run in a terminal for a person"},
	} {
		t.Setenv("TMUX", tt.tmux)
		launchIsTerminal = func() bool { return tt.terminal }
		err := runLaunch(append([]string{"--iterm-tab"}, tt.args...))
		if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), tt.want) {
			t.Fatalf("%v: error = %v, want %q", tt.args, err, tt.want)
		}
	}
}

func snapshotLaunchTree(t *testing.T, root string) map[string]string {
	t.Helper()
	contents := make(map[string]string)
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			contents[path] = fmt.Sprintf("directory %o", info.Mode().Perm())
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		contents[path] = string(data)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return contents
}

func TestExternalMailboxAppearsInWhoButNotLaunchPlan(t *testing.T) {
	setupProjectFixture(t, "claude")
	project, _ := launchCLIFixture(t, "collab")
	if _, err := captureEnvStdout(t, func() error {
		return runSetup([]string{"-y", "--external", "mayor", "--json"})
	}); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(project, defaultCoopRoot, "collab")
	out, err := captureEnvStdout(t, func() error { return runWho([]string{"--root", root, "--json"}) })
	var scopes []struct {
		Name   string
		Agents []struct{ Handle string }
	}
	if err != nil || json.Unmarshal([]byte(out), &scopes) != nil {
		t.Fatalf("who: %v %s", err, out)
	}
	found := false
	for _, scope := range scopes {
		for _, agent := range scope.Agents {
			if scope.Name == "collab" && agent.Handle == "mayor" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("external mailbox missing: %s", out)
	}
	out, _, err = captureEnvOutput(t, func() error { return runLaunch([]string{"--dry-run", "--json"}) })
	var result launch.ReconcileResult
	if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &result) != nil ||
		result.Reason != "untrusted_config_digest" || !reflect.DeepEqual(result.External, []string{"mayor"}) ||
		result.Plan == nil || len(result.Plan.Agents) != 1 || result.Plan.Agents[0].Handle != "claude" {
		t.Fatalf("launch: %v %s", err, out)
	}
}
