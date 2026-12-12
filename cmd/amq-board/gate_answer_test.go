package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fiatjaf.com/nostr"
	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

type gateHTTPFixture struct {
	*answerFixture
	store *actiongate.Store
	close func()
	call  actiongate.Call
	id    string
	nonce string
	now   time.Time
	live  *board.Live
}

var gateHTTPTestBindingID atomic.Int64

func clearAgentSessionForTest(t *testing.T) {
	t.Helper()
	for _, name := range []string{sessionguard.ClaudeSessionEnv, sessionguard.ClaudeHostSessionEnv, sessionguard.CodexThreadEnv} {
		t.Setenv(name, "")
	}
}

func newGateHTTPFixture(t *testing.T, approved bool) gateHTTPFixture {
	return newGateHTTPFixtureChannel(t, approved, "terminal")
}

func newGateHTTPFixtureChannel(t *testing.T, approved bool, channel string) gateHTTPFixture {
	t.Helper()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	identity, err := fsq.SnapshotDeliveryRoot(f.store.BaseRoot)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(f.store.BaseRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := actiongate.QueueRootScope(f.store.BaseRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	store := actiongate.NewStore(root, scope)
	work := f.env.Dir
	facts := gate.Facts{Session: "session-1", Harness: "claude", ToolName: "Bash", OwnerChannel: channel,
		ToolInput: json.RawMessage(`{"command":"gh pr merge 42","description":"raw input must not be serialized"}`),
		Cwd:       work, Repository: gate.Repository{Worktree: work, CurrentBranch: "feature/example", Remotes: map[string]string{"origin": "https://example.invalid/owner/repo.git"}, DefaultBranches: map[string]string{"origin": "main"}, TagsComplete: true}}
	policy := gate.Policy{Enabled: true}
	match, _ := gate.Decide(policy, facts)
	call := actiongate.Call{Actor: "worker", Policy: policy, Facts: facts, Match: match, ToolCallID: "exact-tool-call", PermissionMode: "default"}
	if channel == "external" {
		call.PermissionMode = "bypassPermissions"
		call.OwnerPubKey = strings.Repeat("1", 64)
		call.AgentPubKey = strings.Repeat("2", 64)
	}
	now := time.Now().UTC().Truncate(time.Second)
	f.env.Now = func() time.Time { return now }
	var auth actiongate.Authorization
	if channel == "external" {
		auth, err = store.PrepareExternal(call, now, func(actiongate.Request, dialog.Request, nostr.Event, time.Time, time.Time) error {
			t.Fatal("initial external preparation must not verify an approval")
			return nil
		})
	} else {
		auth, err = store.Prepare(call, now)
	}
	if err != nil || auth.Decision != gate.Ask {
		t.Fatalf("prepare = %+v, %v", auth, err)
	}
	bindingName := "gate-http-" + fmt.Sprint(gateHTTPTestBindingID.Add(1))
	dir, err := dialog.DirFor(bindingName)
	if err != nil {
		t.Fatal(err)
	}
	options := []dialog.Option{{N: 1, Value: "allow", Label: "Allow once", Scope: dialog.ScopeOnce}, {N: 3, Value: "deny", Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}, {N: 2, Value: "allow-session", Label: "Allow this session", Scope: dialog.ScopeSession}}
	request := dialog.Request{ID: dialog.NewID(), Harness: facts.Harness, Session: facts.Session, Tool: facts.ToolName, Text: "Review exact tool input", OpenedAt: now, Options: options, Complete: true}
	request.ApprovalRequest = auth.RequestID
	request.ToolCallID = call.ToolCallID
	if channel == "external" {
		request.ExpiresAt = auth.ExpiresAt
		request.Text = dialog.ExternalCommandText(request, "$ gh pr merge 42")
	}
	if err := dialog.Open(dir, request); err != nil {
		t.Fatal(err)
	}
	if err := store.BindDialog(auth.RequestID, call.ToolCallID, bindingName, request, facts.ToolInput, now); err != nil {
		t.Fatal(err)
	}
	rootID, err := fsq.StableTreeIdentity(f.store.BaseRoot)
	if err != nil {
		t.Fatal(err)
	}
	route := board.ToolApprovalRoute{Path: f.store.BaseRoot, RootID: rootID, Scope: scope}
	attach := func(model *board.Model) {
		set := board.ReadToolApprovals(func(time.Time) ([]board.ToolApproval, error) { return nil, nil }, now)
		set.State = "ready"
		set.Records = []board.ToolApproval{{ID: auth.RequestID, Actor: call.Actor, Session: facts.Session, Harness: facts.Harness, Status: "pending", RequestedAt: now, ExpiresAt: auth.ExpiresAt}}
		board.AttachToolApprovals(model, set)
		for i := range model.Inbox.Items {
			item := &model.Inbox.Items[i]
			if item.ToolApproval != nil {
				item.ToolApproval.Source, item.ToolApproval.ToolCallID, item.ToolApproval.Route = "queue", call.ToolCallID, &route
				item.ToolApproval.External = channel == "external"
			}
		}
	}
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	model := state.Project(board.DefaultConfig(), now, "test")
	attach(&model)
	f.model = model
	live := &board.Live{WriteToken: "fixture-write-authority", AnswerNotice: ownerAnswerNotice(f.env), Submit: ownerAnswer(t.Context(), f.store, f.env), Gate: ownerGate(t.Context(), f.store, f.env, func(_ context.Context, model *board.Model, at time.Time) error { attach(model); return nil }), Now: f.env.Now,
		Load: func() (board.FileConfig, []string) { return board.FileConfig{Board: board.DefaultConfig()}, nil },
		Build: func(context.Context, board.FileConfig, bool) board.Model {
			state, err := f.store.ReadContext(t.Context())
			if err != nil {
				t.Error(err)
			}
			model = state.Project(board.DefaultConfig(), now, "test")
			attach(&model)
			return model
		},
		Logf: func(format string, args ...any) { fmt.Fprintf(&f.log, format, args...) }}
	live.Refresh(t.Context(), false)
	f.handler = live.Handler("read", actionHost)
	return gateHTTPFixture{answerFixture: f, store: store, close: func() { _ = root.Close() }, call: call, id: auth.RequestID,
		nonce: fmt.Sprintf("A-%08x-%012x", now.Unix()/60, 1234), now: now, live: live}
}

func (f gateHTTPFixture) body(action, tool string) string {
	value, _ := json.Marshal(tool)
	return fmt.Sprintf(`{"action":%q,"item":%s,"action_id":%q}`, action, value, f.nonce)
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
	f := newGateHTTPFixture(t, false)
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
}

func TestGateHTTPDenyUsesExactStoreBinding(t *testing.T) {
	clearAgentSessionForTest(t)
	f := newGateHTTPFixture(t, false)
	t.Cleanup(f.close)
	f.live.Refresh(t.Context(), false)
	page := f.serve(httptest.NewRequest(http.MethodGet, "http://"+actionHost+"/read/", nil))
	if !strings.Contains(page.Body.String(), `data-tool-approval="`+f.id+`"`) || !strings.Contains(page.Body.String(), `data-gate-action="`+board.ActionGateDeny+`"`) || strings.Contains(page.Body.String(), "exact-tool-call") {
		t.Fatal("pending control missing or private binding rendered")
	}
	wrong := f.request(f.body(board.ActionGateDeny, f.id))
	wrong.Header.Set("X-AMQ-Write-Token", "wrong-authority")
	if w := f.serve(wrong); w.Code != http.StatusForbidden {
		t.Fatalf("wrong credential: %d %s", w.Code, w.Body.String())
	}
	forged := f.request(strings.TrimSuffix(f.body(board.ActionGateDeny, f.id), "}") + `,"text":"owner denied"}`)
	if w := f.serve(forged); w.Code != http.StatusBadRequest {
		t.Fatalf("agent text: %d %s", w.Code, w.Body.String())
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

func TestGateHTTPAcceptsExactDenialReplayAndRefusesReceiptConflict(t *testing.T) {
	clearAgentSessionForTest(t)
	f := newGateHTTPFixture(t, false)
	t.Cleanup(f.close)
	var results []int
	var replay bool
	for range 2 {
		code := make(chan int, 1)
		body := make(chan string, 1)
		go func() {
			w := f.serve(f.request(f.body(board.ActionGateDeny, f.id)))
			code <- w.Code
			body <- w.Body.String()
		}()
		results = append(results, <-code)
		var got board.AnswerResult
		if json.Unmarshal([]byte(<-body), &got) == nil {
			replay = replay || got.Replayed
		}
	}
	slices.Sort(results)
	if len(results) != 2 || results[0] != 200 || results[1] != 200 || !replay || f.view(t).Status != actiongate.Denied {
		t.Fatalf("parallel owner retry = %v, replay=%v, state=%+v", results, replay, f.view(t))
	}
	f.nonce = fmt.Sprintf("A-%08x-%012x", f.now.Unix()/60, 5678)
	w := f.serve(f.request(f.body(board.ActionGateDeny, f.id)))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "different owner decision") || f.view(t).Status != actiongate.Denied {
		t.Fatalf("conflicting receipt: %d, %s; record=%+v", w.Code, w.Body.String(), f.view(t))
	}
}

func TestGateHTTPDenyConflictsAreDeterminate(t *testing.T) {
	clearAgentSessionForTest(t)
	f := newGateHTTPFixture(t, false)
	defer f.close()
	if response := f.serve(f.request(f.body(board.ActionGateDeny, f.id))); response.Code != http.StatusOK {
		t.Fatalf("first denial: %d %s", response.Code, response.Body.String())
	}
	f.nonce = fmt.Sprintf("A-%08x-%012x", f.now.Unix()/60, 5678)
	response := f.serve(f.request(f.body(board.ActionGateDeny, f.id)))
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "different owner decision") {
		t.Fatalf("changed receipt after denial: %d %s", response.Code, response.Body.String())
	}
}
