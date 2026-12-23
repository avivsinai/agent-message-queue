package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func queueScopeHookCall(t *testing.T) actiongate.Call {
	t.Helper()
	work := filepath.Join("/workspace", "agent")
	policy := gate.Policy{Enabled: true}
	facts := gate.Facts{
		Session: "harness-1", Harness: harnessClaude, Cwd: work, OwnerChannel: "terminal",
		ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"gh pr merge 42 --repo github.com/example/project --match-head-commit 0123456789abcdef0123456789abcdef01234567","actor":"wrong-seat","base_root":"/wrong-root","queue_session":"wrong-session","harness_session":"wrong-harness"}`),
		Repository:        gate.Repository{Worktree: work, CurrentBranch: "feature/test", TagsComplete: true},
		PullRequestTarget: "42", PullRequestRepo: "github.com/example/project", PullRequestHead: testPullRequestHead,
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

func TestGateScopeVerifyBindingSymlinkedRootAndAfterClear(t *testing.T) {
	for _, tc := range []struct {
		name           string
		symlinkRoot    bool
		boundSession   string
		currentSession string
		externalGate   bool
	}{
		{name: "symlinked_root", symlinkRoot: true, boundSession: "session-1", currentSession: "session-1"},
		{name: "after_clear", boundSession: "session-before-clear", currentSession: "session-after-clear"},
		{name: "external_gate_refreshes_after_clear", boundSession: "session-before-clear", currentSession: "session-after-clear", externalGate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv(binding.EnvPath, filepath.Join(home, ".amq", "remote", "binding.json"))
			realBase := t.TempDir()
			realRoot := filepath.Join(realBase, "fleet")
			if err := os.MkdirAll(realRoot, 0o700); err != nil {
				t.Fatal(err)
			}
			canonRoot, err := filepath.EvalSymlinks(realRoot)
			if err != nil {
				t.Fatal(err)
			}
			scopeBase, scopeRoot := realBase, realRoot
			if tc.symlinkRoot {
				linkBase := filepath.Join(t.TempDir(), "base-link")
				if err := os.Symlink(realBase, linkBase); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				scopeBase = linkBase
				scopeRoot = filepath.Join(linkBase, "fleet")
			}
			baseID, err := fsq.StableTreeIdentity(scopeBase)
			if err != nil {
				t.Fatal(err)
			}
			rootID, err := fsq.StableTreeIdentity(scopeRoot)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("AM_ME", "seat")
			t.Setenv("AM_ROOT", scopeRoot)
			t.Setenv("AM_BASE_ROOT", scopeBase)
			t.Setenv("AM_SESSION", "fleet")
			t.Setenv("AM_ROOT_ID", rootID)
			t.Setenv("AM_BASE_ROOT_ID", baseID)

			scope, err := openGateScope(home, tc.currentSession)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(scope.Close)

			b := binding.Binding{
				Carrier:        binding.CarrierMailbox,
				Root:           canonRoot,
				Handle:         "seat",
				Name:           "seat-fleet",
				Harness:        harnessClaude,
				HarnessSession: tc.boundSession,
			}
			if tc.externalGate {
				ancestors := launch.Ancestors()
				if len(ancestors) == 0 {
					t.Skip("no process ancestry on this platform")
				}
				configDir := t.TempDir()
				t.Setenv("CLAUDE_CONFIG_DIR", configDir)
				if err := os.MkdirAll(registryDir(configDir), 0o700); err != nil {
					t.Fatal(err)
				}
				reg := `{"pid":` + strconv.Itoa(ancestors[0].PID) + `,"sessionId":"` + tc.currentSession + `","cwd":` + strconv.Quote(realBase) + `}`
				if err := os.WriteFile(filepath.Join(registryDir(configDir), strconv.Itoa(ancestors[0].PID)+".json"), []byte(reg), 0o600); err != nil {
					t.Fatal(err)
				}
				b.Holder = ancestors[0]
				b.ConfigDir = configDir
			}
			if err := binding.WriteNamed(b); err != nil {
				t.Fatal(err)
			}
			if err := scope.verifyBinding(b.Name, tc.currentSession); err != nil {
				t.Fatalf("verifyBinding(%s) = %v, want nil", tc.name, err)
			}
			if !tc.externalGate {
				return
			}
			now := time.Now().UTC()
			newTranscript := filepath.Join(t.TempDir(), tc.currentSession+".jsonl")
			call := queueScopeHookCall(t)
			call.Actor = scope.actor
			call.Facts.Session = tc.currentSession
			call.Facts.OwnerChannel = "external"
			call.Facts.ToolInput = json.RawMessage(`{"command":"gh pr merge 42 --repo github.com/example/project --match-head-commit 0123456789abcdef0123456789abcdef01234567"}`)
			call.PermissionMode = "bypassPermissions"
			call.OwnerPubKey = strings.Repeat("a", 64)
			call.AgentPubKey = strings.Repeat("b", 64)
			in := permissionInput{
				SessionID:      tc.currentSession,
				TranscriptPath: newTranscript,
				ToolName:       "Bash",
				ToolUseID:      call.ToolCallID,
				ToolInput:      call.Facts.ToolInput,
				Cwd:            call.Facts.Cwd,
			}
			auth, err := scope.Store().PrepareExternal(call, now, externalBindingVerifier(scope, in, externalApprovalVerifier(home, in, "")))
			if err != nil || auth.Decision != gate.Ask || auth.RequestID == "" {
				t.Fatalf("PrepareExternal = %+v, %v", auth, err)
			}
			res := requestExternalGate(scope, in, auth, "", now)
			if !strings.Contains(res.Reason, "approval requested") {
				t.Fatalf("requestExternalGate after /clear = %+v, want approval requested", res)
			}
			updated, err := binding.ReadNamed(b.Name)
			if err != nil || updated.HarnessSession != tc.currentSession || updated.Transcript != newTranscript {
				t.Fatalf("updated binding = %+v, %v; want session %q and transcript %q", updated, err, tc.currentSession, newTranscript)
			}
			dir, err := dialog.DirFor(b.Name)
			if err != nil {
				t.Fatal(err)
			}
			if reqs, err := dialog.Requests(dir); err != nil || len(reqs) != 1 || reqs[0].Session != tc.currentSession {
				t.Fatalf("opened dialogs = %+v, %v", reqs, err)
			}
		})
	}
}
