package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func launchApprovalStore(t *testing.T, root string) board.Store {
	t.Helper()
	identity, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(root, identity, "host:test")
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestLaunchAskOwnerReusesRequestWithoutLaunchMutation(t *testing.T) {
	project, state := launchCLIFixture(t, "collab")
	root := filepath.Join(project, defaultCoopRoot, "collab")
	rootBefore := snapshotLaunchTree(t, root)
	stateBefore := snapshotLaunchTree(t, state)

	stdout, _, err := captureEnvOutput(t, func() error {
		return runLaunchEngine([]string{"--session", "collab", "--ask-owner"})
	})
	if err != nil {
		t.Fatal(err)
	}
	actionID := strings.TrimSpace(stdout)
	if !strings.HasPrefix(actionID, "A-") || strings.Contains(actionID, "\n") {
		t.Fatalf("request stdout = %q", stdout)
	}
	again, _, err := captureEnvOutput(t, func() error {
		return runLaunchEngine([]string{"--session", "collab", "--ask-owner"})
	})
	if err != nil || strings.TrimSpace(again) != actionID {
		t.Fatalf("reused request: %v, %q", err, again)
	}
	if got := snapshotLaunchTree(t, root); !reflect.DeepEqual(got, rootBefore) {
		t.Fatalf("session state changed: before=%v after=%v", rootBefore, got)
	}
	if got := snapshotLaunchTree(t, state); !reflect.DeepEqual(got, stateBefore) {
		t.Fatalf("trust state changed: before=%v after=%v", stateBefore, got)
	}

	base := classifyRoot(root)
	record, found, err := launchApprovalStore(t, base).ReadOwnerAction(actionID)
	if err != nil || !found || record.TeamRequest == nil || record.TeamRequest.Launch == nil {
		t.Fatalf("saved launch request: found=%v err=%v record=%#v", found, err, record)
	}
	request := *record.TeamRequest.Launch
	if request.Session != "collab" || request.OnLive != launch.OnLiveRefuse || !launch.ValidTrustDigest(request.TrustDigest) ||
		request.ProjectRoot != project || request.AMQPath == "" || record.TeamRequest.Requester.Handle != reservedHumanHandle {
		t.Fatalf("request = %#v, requester = %#v", request, record.TeamRequest.Requester)
	}
	for _, part := range []string{"Also trusted", "Launch plan (" + request.TrustDigest + "):", request.AMQPath, `"/usr/bin/true"`} {
		if !strings.Contains(request.Question, part) {
			t.Errorf("question does not contain %q:\n%s", part, request.Question)
		}
	}
}

func TestLaunchTrustDigestRequiresExactOwnerApproval(t *testing.T) {
	project, state := launchCLIFixture(t, "collab")
	stdout, _, err := captureEnvOutput(t, func() error {
		return runLaunchEngine([]string{"--session", "collab", "--ask-owner"})
	})
	if err != nil {
		t.Fatal(err)
	}
	base := classifyRoot(filepath.Join(project, defaultCoopRoot, "collab"))
	record, found, err := launchApprovalStore(t, base).ReadOwnerAction(strings.TrimSpace(stdout))
	if err != nil || !found {
		t.Fatalf("read request: %v, %v", found, err)
	}
	digest := record.TeamRequest.Launch.TrustDigest
	root := filepath.Join(project, defaultCoopRoot, "collab")
	rootBefore := snapshotLaunchTree(t, root)
	stateBefore := snapshotLaunchTree(t, state)

	wrong := "sha256:" + strings.Repeat("0", 64)
	if wrong == digest {
		wrong = strings.Repeat("1", 64)
	}
	_, _, mismatch := captureEnvOutput(t, func() error {
		return runLaunchEngine([]string{"--session", "collab", "--trust-digest", wrong, "--json"})
	})
	if GetExitCode(mismatch) != ExitActionRequired || !strings.Contains(mismatch.Error(), "untrusted_config_digest") {
		t.Fatalf("mismatch = %v", mismatch)
	}

	t.Setenv("AI_AGENT", "test-agent")
	_, _, refused := captureEnvOutput(t, func() error {
		return runLaunchEngine([]string{"--session", "collab", "--trust-digest", digest, "--json"})
	})
	if GetExitCode(refused) != ExitContextMismatch || !strings.Contains(refused.Error(), "saving launch trust") {
		t.Fatalf("agent approval = %v", refused)
	}
	if got := snapshotLaunchTree(t, root); !reflect.DeepEqual(got, rootBefore) {
		t.Fatalf("refused approvals changed session state: before=%v after=%v", rootBefore, got)
	}
	if got := snapshotLaunchTree(t, state); !reflect.DeepEqual(got, stateBefore) {
		t.Fatalf("refused approvals changed trust state: before=%v after=%v", stateBefore, got)
	}
	t.Setenv("AI_AGENT", "")
	approved, _, err := captureEnvOutput(t, func() error {
		return runLaunchEngine([]string{"--session", "collab", "--trust-digest", digest, "--json"})
	})
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("approved launch: %v\n%s", err, approved)
	}
	var result launch.ReconcileResult
	if err := json.Unmarshal([]byte(approved), &result); err != nil || result.Outcome != launch.OutcomeCommandsEmitted || result.SemanticDigest != digest {
		t.Fatalf("approved result: %v, %#v\n%s", err, result, approved)
	}
}

func TestLaunchAskOwnerRefusalsCreateNoAdditionalCard(t *testing.T) {
	project, state := launchCLIFixture(t, "collab")
	root := filepath.Join(project, defaultCoopRoot, "collab")
	for _, args := range [][]string{
		{"--session", "collab", "--ask-owner", "--dry-run"},
		{"--session", "collab", "--ask-owner", "--fresh"},
		{"--session", "collab", "--ask-owner", "--trust-digest", strings.Repeat("a", 64)},
		{"--session", "collab", "--trust-digest", strings.Repeat("a", 64)},
	} {
		_, _, err := captureEnvOutput(t, func() error { return runLaunchEngine(args) })
		if GetExitCode(err) != ExitUsage {
			t.Fatalf("%v: %v", args, err)
		}
	}
	base := classifyRoot(root)
	store := launchApprovalStore(t, base)
	if _, err := os.Stat(filepath.Join(store.Dir, "owner-actions.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("usage refusal created an owner action: %v", err)
	}
	oldBackends := launchBackends
	launchBackends = func() map[string]launch.Backend { return nil }
	_, _, nonTrust := captureEnvOutput(t, func() error {
		return runLaunchEngine([]string{"--session", "collab", "--ask-owner", "--launcher", "commands"})
	})
	launchBackends = oldBackends
	if GetExitCode(nonTrust) != ExitActionRequired || !strings.Contains(nonTrust.Error(), "non-trust refusal") {
		t.Fatalf("non-trust request = %v", nonTrust)
	}
	if _, statErr := os.Stat(filepath.Join(store.Dir, "owner-actions.jsonl")); !os.IsNotExist(statErr) {
		t.Fatalf("non-trust refusal created an owner action: %v", statErr)
	}
	stdout, _, err := captureEnvOutput(t, func() error {
		return runLaunchEngine([]string{"--session", "collab", "--dry-run", "--json"})
	})
	var plan launch.ReconcileResult
	if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(stdout), &plan) != nil {
		t.Fatalf("dry run: %v, %s", err, stdout)
	}
	projectRoot, _ := filepath.EvalSymlinks(project)
	sessionRoot, _ := filepath.EvalSymlinks(root)
	trust, err := launch.OpenSessionTrustStore(state, projectRoot, "", sessionRoot)
	if err != nil || trust.Replace(launch.TrustRecord{SemanticDigest: plan.SemanticDigest}) != nil {
		t.Fatalf("save trust: %v", err)
	}
	_, _, err = captureEnvOutput(t, func() error {
		return runLaunchEngine([]string{"--session", "collab", "--ask-owner"})
	})
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "already trusted") {
		t.Fatalf("trusted request = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(store.Dir, "owner-actions.jsonl")); !os.IsNotExist(statErr) {
		t.Fatalf("trusted plan created an owner action: %v", statErr)
	}
}
