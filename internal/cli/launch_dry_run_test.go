package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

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

func TestLaunchDryRunRefusesPublicIntentMode(t *testing.T) {
	launchCLIFixture(t, "collab")
	err := runLaunch([]string{"--dry-run", "--plan", "intent.json"})
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "--dry-run uses the committed launch declaration") {
		t.Fatalf("mixed mode error = %v", err)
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
