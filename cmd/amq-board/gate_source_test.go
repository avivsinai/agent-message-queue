package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

type gateSourceApproval struct {
	record actiongate.Request
	input  board.Input
}

func prepareGateSourceApproval(t *testing.T, path string, scope actiongate.RootScope, actor, harnessSession, bindingName string, now time.Time) actiongate.Request {
	t.Helper()
	handle, err := openGateApproval(board.ToolApprovalRoute{Path: path, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = handle.close() }()
	policy := gate.Policy{Enabled: true}
	work := "/tool-fixture/worktree"
	facts := gate.Facts{Session: harnessSession, Harness: "claude", ToolName: "Bash", OwnerChannel: "terminal",
		ToolInput:  json.RawMessage(`{"command":"gh pr merge 42","actor":"foreign-agent","base_root":"/foreign-root"}`),
		Cwd:        work,
		Repository: gate.Repository{Worktree: work, CurrentBranch: "feature/example", Remotes: map[string]string{"origin": "https://example.invalid/owner/repo.git"}, DefaultBranches: map[string]string{"origin": "main"}, TagsComplete: true}}
	match, _ := gate.Decide(policy, facts)
	call := actiongate.Call{Actor: actor, Policy: policy, Facts: facts, Match: match, ToolCallID: bindingName + "-tool", PermissionMode: "default"}
	auth, err := handle.store.Prepare(call, now)
	if err != nil || auth.Decision != gate.Ask {
		t.Fatalf("prepare: %+v, %v", auth, err)
	}
	dir, err := dialog.DirFor(bindingName)
	if err != nil {
		t.Fatal(err)
	}
	request := dialog.Request{ID: dialog.NewID(), Harness: facts.Harness, Session: harnessSession, Tool: facts.ToolName, Text: "Review exact input", Complete: true, OpenedAt: now,
		ApprovalRequest: auth.RequestID, ToolCallID: call.ToolCallID,
		Options: []dialog.Option{{N: 1, Value: "allow", Label: "Allow once", Scope: dialog.ScopeOnce}, {N: 2, Value: "deny", Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}}
	if err := dialog.Open(dir, request); err != nil {
		t.Fatal(err)
	}
	if err := handle.store.BindDialog(auth.RequestID, call.ToolCallID, bindingName, request, facts.ToolInput, now); err != nil {
		t.Fatal(err)
	}
	record, err := handle.store.View(auth.RequestID, now)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func newGateSourceFixture(t *testing.T) (*answerFixture, gateSourceApproval) {
	t.Helper()
	clearAgentSessionForTest(t)
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	now := time.Now().UTC().Truncate(time.Second)
	f.env.Now = func() time.Time { return now }
	return f, gateSourceApproval{
		input: board.Input{Results: []board.NamedResult{{Name: "amq", Result: board.Result{Status: board.StatusOK, AMQ: &board.AMQContext{
			BaseRoot:      f.store.BaseRoot,
			Sessions:      []board.SessionInfo{{Path: f.store.BaseRoot}},
			Conversations: []board.Conversation{{Handle: "worker", Provider: "claude", ID: "harness-1", State: "ready"}},
		}, Roster: []board.RosterEntry{{Handle: "worker", ValidHandle: true}}}}}},
	}
}

func gateSourceHTTP(t *testing.T, native bool, wantAction string) {
	t.Helper()
	f, fixture := newGateSourceFixture(t)
	scope := actiongate.RootScope{}
	path := amqhome.Under(t.TempDir())
	t.Setenv("HOME", filepath.Dir(path))
	if native {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := binding.WriteNamed(binding.Binding{Carrier: binding.CarrierNative, Name: "native-binding", Root: f.store.BaseRoot,
			Target: "claude:12345", NativeSession: "native-1", Harness: "claude", BoundAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
			t.Fatal(err)
		}
		fixture.record = prepareGateSourceApproval(t, path, scope, actiongate.NativeActor, "native-1", "native-binding", f.env.Now())
	}
	scope, err := actiongate.QueueRootScope(f.store.BaseRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	if !native {
		fixture.record = prepareGateSourceApproval(t, f.store.BaseRoot, scope, "worker", "harness-1", "queue-binding", f.env.Now())
	}
	state, err := f.store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	fixture.input.Dir, fixture.input.Now = state.Input.Dir, state.Input.Now
	state, err = f.store.CommitState(t.Context(), board.Acquisition{ProjectID: state.ProjectID, Input: fixture.input})
	if err != nil {
		t.Fatal(err)
	}
	model := state.ProjectFresh(board.DefaultConfig(), f.env.Now(), "test", f.store.Freshness())
	retained := false
	live := &board.Live{Now: f.env.Now, WriteToken: "fixture-write-authority", Logf: t.Logf, Ctx: t.Context(),
		Load:       func() (board.FileConfig, []string) { return board.FileConfig{Board: board.DefaultConfig()}, nil },
		Build:      func(context.Context, board.FileConfig, bool) board.Model { return model },
		ReadyBytes: func(context.Context, board.Config, uint64, int64) bool { return retained },
		Gate:       ownerGate(t.Context(), f.store, f.env, gateApprovals), GateApprovals: gateApprovals,
	}
	live.ReadRequests()
	if !live.Refresh(t.Context(), false) {
		t.Fatal("source refresh did not complete")
	}
	retained = true
	response := httptest.NewRecorder()
	live.Handler("read", "board.example").ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://board.example/read/", nil))
	rendered := response.Body.String()
	if response.Code != http.StatusOK || !strings.Contains(rendered, fixture.record.ID) {
		t.Fatalf("read: %d, approval %s absent", response.Code, fixture.record.ID[:10])
	}
	if strings.Contains(rendered, fixture.record.ToolCallID) || strings.Contains(rendered, "foreign-agent") || strings.Contains(rendered, "base_root") {
		t.Fatal("private tool binding or raw input reached the board")
	}
	if native && (strings.Contains(rendered, "native-1") || strings.Contains(rendered, "native-binding")) {
		t.Fatal("a native session or binding reached the board")
	}
	if !native && strings.Contains(rendered, "harness-1") {
		t.Fatal("a queue harness session reached the board")
	}
	if wantAction == "" {
		return
	}
	nonce := fmt.Sprintf("A-%08x-%012x", f.env.Now().Unix()/60, 410)
	body := fmt.Sprintf(`{"action":%q,"item":%q,"action_id":%q}`, wantAction, fixture.record.ID, nonce)
	w := httptest.NewRecorder()
	live.Handler("read", actionHost).ServeHTTP(w, f.request(body))
	if w.Code != http.StatusOK {
		t.Fatalf("owner decision: %d %s", w.Code, w.Body.String())
	}
	afterDecision := httptest.NewRecorder()
	live.Handler("read", "board.example").ServeHTTP(afterDecision, httptest.NewRequest(http.MethodGet, "http://board.example/read/", nil))
	if afterDecision.Code != http.StatusOK || !strings.Contains(afterDecision.Body.String(), "No approval was granted.") || strings.Contains(afterDecision.Body.String(), `data-gate-action="gate.deny"`) {
		t.Fatalf("decision did not replace pending controls with history: HTTP %d", afterDecision.Code)
	}
	recordPath, recordScope := f.store.BaseRoot, scope
	if native {
		recordPath, recordScope = path, actiongate.RootScope{}
	}
	handle, err := openGateApproval(board.ToolApprovalRoute{Path: recordPath, Scope: recordScope})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = handle.close() }()
	got, err := handle.store.View(fixture.record.ID, f.env.Now())
	if err != nil || got.ToolCallID != fixture.record.ToolCallID || got.EvidenceChannel != "board" {
		t.Fatalf("decided record = %+v, %v", got, err)
	}
	if got.Status != actiongate.Denied {
		t.Fatalf("decision = %s", got.Status)
	}
	retry := httptest.NewRecorder()
	live.Handler("read", actionHost).ServeHTTP(retry, f.request(body))
	var repeat board.AnswerResult
	if err := json.Unmarshal(retry.Body.Bytes(), &repeat); err != nil {
		t.Fatal(err)
	}
	if retry.Code != http.StatusOK || repeat.ID != fixture.record.ID || !repeat.Replayed {
		t.Fatalf("same owner receipt did not replay: %d %+v", retry.Code, repeat)
	}
}

func TestGateApprovalFailureKeepsJSONMachineReadable(t *testing.T) {
	clearAgentSessionForTest(t)
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	state, err := f.store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	input := board.Input{Dir: state.Input.Dir, Now: state.Input.Now}
	if _, err := f.store.CommitState(t.Context(), board.Acquisition{ProjectID: state.ProjectID, Input: input}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"AM_ROOT", "AM_ROOT_ID", "AM_BASE_ROOT", "AM_BASE_ROOT_ID", "AM_SESSION", "AM_ME"} {
		value, present := os.LookupEnv(name)
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if present {
				_ = os.Setenv(name, value)
			} else {
				_ = os.Unsetenv(name)
			}
		})
	}
	bin := t.TempDir()
	if err := os.Symlink(buildAnswerCLI(t), filepath.Join(bin, "amq")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Chdir(f.env.Dir)
	code := 0
	stdout, stderr := captureTestOutput(t, func() { code = runWithIO([]string{"--json"}, strings.NewReader(""), &bytes.Buffer{}) })
	if code != 0 {
		t.Fatalf("board JSON exited %d: %s", code, stderr)
	}
	if strings.Contains(stderr, "tool approval read") {
		t.Fatalf("companion read warning contaminated JSON execution: %q", stderr)
	}
	if !json.Valid([]byte(stdout)) {
		t.Fatalf("board output is not one JSON document: %.200s", stdout)
	}
	var model board.Model
	if err := json.Unmarshal([]byte(stdout), &model); err != nil {
		t.Fatal(err)
	}
	if model.ToolApprovals == nil || model.ToolApprovals.State != "unavailable" || !model.Inbox.ToolApprovalsUnavailable {
		t.Fatalf("approval failure was not explicit in the model: %+v", model.ToolApprovals)
	}
}
