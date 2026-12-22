package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzevent"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

type gateHTTPFixture struct {
	handler     http.Handler
	store       *actiongate.Store
	close       func()
	call        actiongate.Call
	id          string
	nonce       string
	now         time.Time
	live        *board.Live
	dialogDir   string
	bindingName string
	dialogID    string
	route       board.ToolApprovalRoute
	boardStore  board.Store
	env         board.Env
}

var gateHTTPTestBindingID atomic.Int64

func clearAgentSessionForTest(t *testing.T) {
	t.Helper()
	clearBoardOwnerIdentity(t)
}

func newGateHTTPFixture(t *testing.T) gateHTTPFixture {
	t.Helper()
	return newGateHTTPFixtureActor(t, "")
}

func newGateHTTPFixtureActor(t *testing.T, actor string) gateHTTPFixture {
	return newGateHTTPFixtureMode(t, actor, false)
}

func newExternalGateHTTPFixture(t *testing.T) gateHTTPFixture {
	return newGateHTTPFixtureMode(t, "", true)
}

func newGateHTTPFixtureMode(t *testing.T, actor string, external bool) gateHTTPFixture {
	t.Helper()
	base := t.TempDir()
	identity, err := fsq.SnapshotDeliveryRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(base, identity)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := actiongate.QueueRootScope(base, "")
	if err != nil {
		_ = root.Close()
		t.Fatal(err)
	}
	store := actiongate.NewStore(root, scope)
	now := time.Now().UTC().Truncate(time.Second)
	facts := gate.Facts{Session: "session-1", Harness: "claude", ToolName: "Bash", OwnerChannel: "terminal",
		ToolInput: json.RawMessage(`{"command":"gh pr merge 42 --repo github.com/example/project --match-head-commit 0123456789abcdef0123456789abcdef01234567","description":"raw input must not be serialized"}`),
		Cwd:       base, Repository: gate.Repository{Worktree: base, CurrentBranch: "feature/example", Remotes: map[string]string{"origin": "https://example.invalid/owner/repo.git"}, DefaultBranches: map[string]string{"origin": "main"}, TagsComplete: true},
		PullRequestTarget: "42", PullRequestRepo: "github.com/example/project", PullRequestHead: "0123456789abcdef0123456789abcdef01234567"}
	policy := gate.Policy{Enabled: true}
	match, _ := gate.Decide(policy, facts)
	call := actiongate.Call{Actor: "worker", Policy: policy, Facts: facts, Match: match, ToolCallID: "exact-tool-call", PermissionMode: "default"}
	var auth actiongate.Authorization
	if external {
		call.PermissionMode = "bypassPermissions"
		call.Facts.OwnerChannel = "external"
		call.OwnerPubKey = strings.Repeat("1", 64)
		call.AgentPubKey = strings.Repeat("2", 64)
		auth, err = store.PrepareExternal(call, now, func(actiongate.Request, dialog.Request, buzzevent.Event, time.Time, time.Time) error {
			t.Fatal("the first external request must not verify an approval")
			return nil
		})
	} else {
		auth, err = store.Prepare(call, now)
	}
	if err != nil || auth.Decision != gate.Ask {
		_ = root.Close()
		t.Fatalf("prepare = %+v, %v", auth, err)
	}
	bindingName := "gate-http-" + fmt.Sprint(gateHTTPTestBindingID.Add(1))
	dir, err := dialog.DirFor(bindingName)
	if err != nil {
		_ = root.Close()
		t.Fatal(err)
	}
	requestText, complete := dialog.BashPermissionText(facts.Cwd, facts.ToolInput)
	request := dialog.Request{ID: dialog.NewID(), Harness: facts.Harness, Session: facts.Session, Tool: facts.ToolName, Text: requestText, Kind: dialog.HistoryKindPermission, OpenedAt: now.Add(-20 * time.Minute), Complete: complete,
		ApprovalRequest: auth.RequestID, ToolCallID: call.ToolCallID,
		Options: []dialog.Option{{N: 1, Value: "allow", Label: "Allow once", Scope: dialog.ScopeOnce}, {N: 2, Value: "hold", Label: "Ask later", Scope: dialog.ScopeOnce}, {N: 3, Value: "deny", Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}}
	if external {
		request.ExpiresAt = auth.ExpiresAt
		request.Text = dialog.ExternalCommandText(request, "$ gh pr merge 42")
	}
	if err := dialog.Open(dir, request); err != nil {
		_ = root.Close()
		t.Fatal(err)
	}
	if err := store.BindDialog(auth.RequestID, call.ToolCallID, bindingName, request, facts.ToolInput, now); err != nil {
		_ = root.Close()
		t.Fatal(err)
	}
	rootID, err := fsq.StableTreeIdentity(base)
	if err != nil {
		_ = root.Close()
		t.Fatal(err)
	}
	boardStore, err := board.NewStore(base, rootID, "fixture-host")
	if err != nil {
		_ = root.Close()
		t.Fatal(err)
	}
	if err := boardStore.Init(t.Context()); err != nil {
		_ = root.Close()
		t.Fatal(err)
	}
	route := board.ToolApprovalRoute{Path: base, RootID: rootID, Scope: scope}
	attach := func(model *board.Model) {
		set := board.ReadToolApprovals(func(time.Time) ([]board.ToolApproval, error) { return nil, nil }, now)
		set.State = "ready"
		set.Records = []board.ToolApproval{{ID: auth.RequestID, Actor: call.Actor, Session: facts.Session, Harness: facts.Harness, Status: "pending", RequestedAt: now, ExpiresAt: auth.ExpiresAt}}
		board.AttachToolApprovals(model, set)
		for i := range model.Inbox.Items {
			item := &model.Inbox.Items[i]
			if item.ToolApproval != nil {
				item.ToolApproval.Source, item.ToolApproval.ToolCallID, item.ToolApproval.Route = "queue", call.ToolCallID, &route
			}
		}
	}
	state, err := boardStore.ReadContext(t.Context())
	if err != nil {
		_ = root.Close()
		t.Fatal(err)
	}
	model := state.Project(board.DefaultConfig(), now, "test")
	attach(&model)
	env := board.Env{Dir: base, Now: func() time.Time { return now }, Run: execRunner{initialActor: actor}}
	live := &board.Live{WriteToken: "fixture-write-authority", Gate: ownerGate(t.Context(), boardStore, env, func(_ context.Context, model *board.Model, at time.Time) error { attach(model); return nil }), Now: env.Now,
		Load: func() (board.FileConfig, []string) { return board.FileConfig{Board: board.DefaultConfig()}, nil },
		Build: func(context.Context, board.FileConfig) board.Model {
			state, err := boardStore.ReadContext(t.Context())
			if err != nil {
				t.Error(err)
			}
			model = state.Project(board.DefaultConfig(), now, "test")
			attach(&model)
			return model
		},
		Logf: func(string, ...any) {}}
	live.Refresh(t.Context())
	return gateHTTPFixture{handler: live.Handler("read", actionHost), store: store, close: func() { _ = root.Close() }, call: call, id: auth.RequestID,
		nonce: fmt.Sprintf("A-%08x-%012x", now.Unix()/60, 1234), now: now, live: live,
		dialogDir: dir, bindingName: bindingName, dialogID: request.ID, route: route, boardStore: boardStore, env: env}
}

func (f gateHTTPFixture) body(action, tool string) string {
	value, _ := json.Marshal(tool)
	return fmt.Sprintf(`{"action":%q,"item":%s,"action_id":%q}`, action, value, f.nonce)
}

func (f gateHTTPFixture) request(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "http://"+actionHost+"/read/actions", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://"+actionHost)
	r.Header.Set("X-AMQ-Write-Token", "fixture-write-authority")
	return r
}

func (f gateHTTPFixture) serve(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func (f gateHTTPFixture) view(t *testing.T) actiongate.Request {
	t.Helper()
	r, err := f.store.View(f.id, f.now)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestGateHTTPRequiresWriteAuthorityAndRejectsAgentText(t *testing.T) {
	clearAgentSessionForTest(t)
	f := newGateHTTPFixture(t)
	defer f.close()
	badToken := f.request(f.body(board.ActionGateDeny, f.id))
	badToken.Header.Set("X-AMQ-Write-Token", "wrong-token")
	response := f.serve(badToken)
	if response.Code != http.StatusForbidden || f.view(t).Status != actiongate.Pending {
		t.Fatalf("bad credential: %d %s; record=%+v", response.Code, response.Body.String(), f.view(t))
	}
	text := strings.TrimSuffix(f.body(board.ActionGateDeny, f.id), "}") + `,"text":"owner denied this"}`
	response = f.serve(f.request(text))
	if response.Code != http.StatusBadRequest || f.view(t).Status != actiongate.Pending {
		t.Fatalf("agent text: %d %s; record=%+v", response.Code, response.Body.String(), f.view(t))
	}
	t.Run("agent session", func(t *testing.T) {
		t.Setenv(sessionguard.ClaudeSessionEnv, "11111111-2222-4333-8444-555555555555")
		response := f.serve(f.request(f.body(board.ActionGateDeny, f.id)))
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), boardOwnerIdentityRefusal) || f.view(t).Status != actiongate.Pending {
			t.Fatalf("agent-session decision: %d %s; record=%+v", response.Code, response.Body.String(), f.view(t))
		}
	})
	t.Run("seat-pinned board", func(t *testing.T) {
		pinned := newGateHTTPFixtureActor(t, "worker")
		defer pinned.close()
		response := pinned.serve(pinned.request(pinned.body(board.ActionGateDeny, pinned.id)))
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "board pinned to seat") || pinned.view(t).Status != actiongate.Pending {
			t.Fatalf("seat-pinned decision: %d %s; record=%+v", response.Code, response.Body.String(), pinned.view(t))
		}
	})
}

func TestGateHTTPDenyAllowsLegacyAccountAliasNotice(t *testing.T) {
	clearAgentSessionForTest(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	writeLegacyAccountAliasConfig(t, "openai", filepath.Join(home, ".codex"))
	f := newGateHTTPFixture(t)
	defer f.close()
	w := f.serve(f.request(f.body(board.ActionGateDeny, f.id)))
	var got board.AnswerResult
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || got.ID != f.id {
		t.Fatalf("gate approval with retired alias notice: %d, %+v, %v, %s", w.Code, got, err, w.Body.String())
	}
	if record := f.view(t); record.Status != actiongate.Denied {
		t.Fatalf("retired alias notice blocked gate decision: %+v", record)
	}
}

func TestGateHTTPDenyUsesExactStoreBinding(t *testing.T) {
	clearAgentSessionForTest(t)
	f := newGateHTTPFixture(t)
	defer f.close()
	f.live.Refresh(t.Context())
	page := f.serve(httptest.NewRequest(http.MethodGet, "http://"+actionHost+"/read/", nil))
	if !strings.Contains(page.Body.String(), `data-tool-approval="`+f.id+`"`) || !strings.Contains(page.Body.String(), `data-gate-action="`+board.ActionGateDeny+`"`) || strings.Contains(page.Body.String(), "exact-tool-call") {
		t.Fatal("pending control missing or private binding rendered")
	}
	w := f.serve(f.request(f.body(board.ActionGateDeny, f.id)))
	var got board.AnswerResult
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || got.ID != f.id || got.ActionID != f.nonce {
		t.Fatalf("owner action: %d, %+v, %v, %s", w.Code, got, err, w.Body.String())
	}
	record := f.view(t)
	if record.Status != actiongate.Denied || record.EvidenceChannel != "board" || record.ToolCallID != f.call.ToolCallID {
		t.Fatalf("record = %+v", record)
	}
	bound, err := dialog.DirRead(record.DialogBinding)
	if err != nil {
		t.Fatal(err)
	}
	_, _, answer, resolved, err := dialog.Lookup(bound, record.DialogID)
	if err != nil || answer.By != dialog.ByBoard || answer.Credential != f.nonce || answer.Event != record.ToolDigest || resolved.By != dialog.ByBoard {
		t.Fatalf("board evidence = %+v/%+v, %v", answer, resolved, err)
	}
	second := f.serve(f.request(f.body(board.ActionGateDeny, f.id)))
	var replay board.AnswerResult
	if err := json.Unmarshal(second.Body.Bytes(), &replay); err != nil || second.Code != http.StatusOK || !replay.Replayed || f.view(t).Status != actiongate.Denied {
		t.Fatalf("exact denial replay: %d, %+v, %v", second.Code, replay, err)
	}
}

func TestGateHTTPDenyReportsBuzzApprovalAsDifferentDecision(t *testing.T) {
	clearAgentSessionForTest(t)
	f := newExternalGateHTTPFixture(t)
	defer f.close()
	view := f.view(t)
	dir, err := dialog.DirRead(view.DialogBinding)
	if err != nil {
		t.Fatal(err)
	}
	wrote, err := dialog.WriteAnswer(dir, dialog.Answer{ID: view.DialogID, Option: 1, By: dialog.ByBuzz, At: f.now.Add(time.Second)})
	if err != nil || !wrote {
		t.Fatalf("write Buzz approval = %t, %v", wrote, err)
	}
	response := f.serve(f.request(f.body(board.ActionGateDeny, f.id)))
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "the request already has a different owner decision; refresh the board") || strings.Contains(response.Body.String(), "Already denied") {
		t.Fatalf("Buzz approval conflict: %d %s", response.Code, response.Body.String())
	}
	_, _, answer, resolved, err := dialog.Lookup(dir, view.DialogID)
	if err != nil || answer == nil || answer.By != dialog.ByBuzz || resolved != nil {
		t.Fatalf("board deny changed Buzz evidence: answer=%+v resolved=%+v err=%v", answer, resolved, err)
	}
	_, private, err := dialog.ReadOwnerDecision(dir, view.DialogID)
	if err != nil || private {
		t.Fatalf("board deny created private evidence: found=%t err=%v", private, err)
	}
}
