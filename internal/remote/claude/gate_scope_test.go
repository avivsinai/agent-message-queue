package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
)

func queueScopeHookCall(t *testing.T) actiongate.Call {
	t.Helper()
	work := filepath.Join("/workspace", "agent")
	policy := gate.Policy{Enabled: true}
	facts := gate.Facts{
		Session: "harness-1", Harness: harnessClaude, Cwd: work, OwnerChannel: "terminal",
		ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"gh pr merge 42","actor":"wrong-seat","base_root":"/wrong-root","queue_session":"wrong-session","harness_session":"wrong-harness"}`),
		Repository: gate.Repository{Worktree: work, CurrentBranch: "feature/test", TagsComplete: true},
	}
	match, err := gate.Decide(policy, facts)
	if err != nil || match.Decision != gate.Ask {
		t.Fatalf("invalid approval-scope fixture: %+v, %v", match, err)
	}
	return actiongate.Call{Policy: policy, Facts: facts, Match: match, ToolCallID: "tool-scope-1", PermissionMode: "default"}
}

func TestGateScopeRecordsVerifiedQueueTuple(t *testing.T) {
	home := t.TempDir()
	base := t.TempDir()
	root := filepath.Join(base, "fleet")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	baseID, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	rootID, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ME", "seat")
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_BASE_ROOT", base)
	t.Setenv("AM_SESSION", "fleet")
	t.Setenv("AM_ROOT_ID", rootID)
	t.Setenv("AM_BASE_ROOT_ID", baseID)
	scope, err := openGateScope(home, "harness-1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(scope.Close)
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	baseConfig := `{"version":1,"agents":["user","late-seat"],"one_way_actions":{"enabled":true}}`
	if err := os.WriteFile(filepath.Join(base, "meta", "config.json"), []byte(baseConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	lazyScope := scope.factScope()
	if lazyScope.ReadBase == nil {
		t.Fatal("queue scope has no lazy base reader")
	}
	lateAgents, known, err := lazyScope.ReadBase()
	if err != nil || !known || !slices.Contains(lateAgents, "late-seat") {
		t.Fatalf("base read after scope load = %v, known %t, %v; want late seat", lateAgents, known, err)
	}
	store := scope.Store()
	if store == nil {
		t.Fatal("verified queue root has no store")
	}
	auth, err := actiongate.NewEngine(store, scope.actor).Authorize(queueScopeHookCall(t), time.Unix(1, 0))
	if err != nil || auth.Decision != gate.Ask {
		t.Fatalf("request preparation = %+v, %v", auth, err)
	}
	r, err := store.View(auth.RequestID, time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	if r.BaseRoot != canonical || r.QueueSession != "fleet" || r.Actor != "seat" || r.HarnessSession != "harness-1" {
		t.Fatalf("recorded tuple = %+v", r)
	}
}

func TestNativeGateScopeDoesNotClaimQueueMembership(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(amqhome.Under(home), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"AM_ROOT", "AM_ME", "AM_BASE_ROOT", "AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	scope, err := openGateScope(home, "harness-1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(scope.Close)
	store := scope.Store()
	if store == nil {
		t.Fatal("native home has no store")
	}
	auth, err := actiongate.NewEngine(store, scope.actor).Authorize(queueScopeHookCall(t), time.Unix(1, 0))
	if err != nil || auth.Decision != gate.Ask {
		t.Fatalf("request preparation = %+v, %v", auth, err)
	}
	r, err := store.View(auth.RequestID, time.Unix(1, 0))
	if err != nil || r.BaseRoot != "" || r.QueueSession != "" || r.Actor != actiongate.NativeActor || r.HarnessSession != "harness-1" {
		t.Fatalf("native tuple = %+v, %v", r, err)
	}
}
