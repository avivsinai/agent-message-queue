package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

func newQueueGateSource(t *testing.T) (*answerFixture, gateSourceApproval, actiongate.Request) {
	t.Helper()
	f, fixture := newGateSourceFixture(t)
	scope, err := actiongate.QueueRootScope(f.store.BaseRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	record := prepareGateSourceApproval(t, f.store.BaseRoot, scope, "worker", "harness-1", "queue-binding", f.env.Now())
	fixture.record = record
	return f, fixture, record
}

func projectGateSourceModel(t *testing.T, f *answerFixture, input board.Input) board.Model {
	t.Helper()
	state, err := f.store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	input.Dir, input.Now = state.Input.Dir, state.Input.Now
	state, err = f.store.CommitState(t.Context(), board.Acquisition{ProjectID: state.ProjectID, Input: input})
	if err != nil {
		t.Fatal(err)
	}
	return state.ProjectFresh(board.DefaultConfig(), f.env.Now(), "test", f.store.Freshness())
}

func decideQueueGateForTest(t *testing.T, f *answerFixture, record actiongate.Request, approvals toolApprovalsForOwner) board.AnswerResult {
	t.Helper()
	return ownerGate(t.Context(), f.store, f.env, approvals)(t.Context(), board.AnswerRequest{
		Action: board.ActionGateDeny, Item: record.ID,
		ActionID: fmt.Sprintf("A-%08x-%012x", f.env.Now().Unix()/60, 77),
	})
}

func requireQueueGatePending(t *testing.T, f *answerFixture, record actiongate.Request) {
	t.Helper()
	scope, err := actiongate.QueueRootScope(f.store.BaseRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	handle, err := openGateApproval(board.ToolApprovalRoute{Path: f.store.BaseRoot, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = handle.close() }()
	got, err := handle.store.View(record.ID, f.env.Now())
	if err != nil || got.Status != actiongate.Pending || got.EvidenceChannel != "" || got.DecidedAt != nil {
		t.Fatalf("refused decision changed state: %+v, %v", got, err)
	}
}

func TestGateDecisionRefusesAgentShell(t *testing.T) {
	f := newGateHTTPFixture(t, true)
	defer f.close()
	t.Setenv(sessionguard.ClaudeSessionEnv, "11111111-2222-4333-8444-555555555555")
	response := f.serve(f.request(f.body(board.ActionGateDeny, f.id)))
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "unpinned owner terminal") || f.view(t).Status != actiongate.Pending {
		t.Fatalf("agent-shell decision: HTTP %d %s; record=%+v", response.Code, response.Body.String(), f.view(t))
	}
}

func TestNativeBindingMustMatchPublishedRoot(t *testing.T) {
	f, fixture := newGateSourceFixture(t)
	home := amqhome.Under(t.TempDir())
	t.Setenv("HOME", filepath.Dir(home))
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "other-project", ".agent-mail")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := binding.WriteNamed(binding.Binding{Carrier: binding.CarrierNative, Name: "other-binding", Target: "claude:999",
		Root: other, NativeSession: "native-other", Harness: "claude", BoundAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	record := prepareGateSourceApproval(t, home, actiongate.RootScope{}, actiongate.NativeActor, "native-other", "other-binding", f.env.Now())
	m := projectGateSourceModel(t, f, fixture.input)
	if err := gateApprovals(t.Context(), &m, f.env.Now()); err != nil {
		t.Fatal(err)
	}
	result := decideQueueGateForTest(t, f, record, gateApprovals)
	if pendingGateItems(m) != 0 || m.ToolApprovals.OutsideBoard != 1 || result.ID != "" {
		t.Fatalf("foreign binding: shown=%d outside=%d result=%+v", pendingGateItems(m), m.ToolApprovals.OutsideBoard, result)
	}
}

func TestMissingQueueMembershipMakesApprovalsUnavailable(t *testing.T) {
	f, fixture, record := newQueueGateSource(t)
	fixture.input.Results[0].Result.AMQ = nil
	fixture.input.Results[0].Result.Status = board.StatusUnavailable
	m := projectGateSourceModel(t, f, fixture.input)
	err := gateApprovals(t.Context(), &m, f.env.Now())
	if err == nil || m.ToolApprovals.State != "unavailable" || pendingGateItems(m) != 0 || len(m.ToolApprovals.Records) != 0 {
		t.Fatalf("unknown membership became empty: state=%+v err=%v", m.ToolApprovals, err)
	}
	requireQueueGatePending(t, f, record)
}

func TestRevokedConversationCannotDecidePendingCall(t *testing.T) {
	f, fixture, record := newQueueGateSource(t)
	fixture.input.Results[0].Result.AMQ.Conversations[0].State = "revoked"
	m := projectGateSourceModel(t, f, fixture.input)
	if err := gateApprovals(t.Context(), &m, f.env.Now()); err != nil {
		t.Fatal(err)
	}
	result := decideQueueGateForTest(t, f, record, gateApprovals)
	if result.ID != "" || pendingGateItems(m) != 0 {
		t.Fatalf("revoked conversation approved: %+v", result)
	}
	requireQueueGatePending(t, f, record)
}

func TestGateDecisionRefusesSeatPinnedBoard(t *testing.T) {
	f, fixture, record := newQueueGateSource(t)
	projectGateSourceModel(t, f, fixture.input)
	runner := f.env.Run.(execRunner)
	runner.initialActor = "worker"
	f.env.Run = runner
	result := decideQueueGateForTest(t, f, record, gateApprovals)
	if result.ID != "" || !strings.Contains(result.Reason, "board pinned to seat") {
		t.Fatalf("seat-pinned decision: %+v", result)
	}
	requireQueueGatePending(t, f, record)
}

func TestGateDecisionRefusesChangedBoardBaseIdentity(t *testing.T) {
	f, fixture, record := newQueueGateSource(t)
	projectGateSourceModel(t, f, fixture.input)
	state, err := f.store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	broken := f.store
	broken.BaseRootID = "different-root-identity"
	result := submitGate(t.Context(), broken, f.env, state, board.AnswerRequest{
		Action: board.ActionGateDeny, Item: record.ID,
		ActionID: fmt.Sprintf("A-%08x-%012x", f.env.Now().Unix()/60, 77),
	}, gateApprovals)
	if result.ID != "" || !strings.Contains(result.Reason, "root identity changed") {
		t.Fatalf("changed board identity: %+v", result)
	}
	requireQueueGatePending(t, f, record)
}

func TestGateDecisionRefusesStalePublishedView(t *testing.T) {
	f, fixture, record := newQueueGateSource(t)
	projectGateSourceModel(t, f, fixture.input)
	snap, err := f.store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// Advance from the publication, not a fixture clock captured before a
	// potentially slow CLI build. The stale margin must hold under load.
	later := snap.SourceObservedAt(f.store.Freshness()).Add(board.FreshnessWindow(board.DefaultConfig()) + time.Second)
	f.env.Now = func() time.Time { return later }
	result := decideQueueGateForTest(t, f, record, gateApprovals)
	if result.ID != "" || !strings.Contains(result.Reason, "published view is stale") {
		t.Fatalf("stale decision: %+v", result)
	}
	requireQueueGatePending(t, f, record)
}

func TestGateDecisionRefusesApprovalReadFailure(t *testing.T) {
	f, fixture, record := newQueueGateSource(t)
	projectGateSourceModel(t, f, fixture.input)
	result := decideQueueGateForTest(t, f, record, func(context.Context, *board.Model, time.Time) error {
		return errors.New("approval read failed")
	})
	if result.ID != "" || !strings.Contains(result.Reason, "approval state could not be verified") {
		t.Fatalf("failed approval read: %+v", result)
	}
	requireQueueGatePending(t, f, record)
}

func TestGateDecisionRefusesChangedToolCall(t *testing.T) {
	f, fixture, record := newQueueGateSource(t)
	projectGateSourceModel(t, f, fixture.input)
	result := decideQueueGateForTest(t, f, record, func(ctx context.Context, m *board.Model, now time.Time) error {
		if err := gateApprovals(ctx, m, now); err != nil {
			return err
		}
		for i := range m.Inbox.Items {
			if approval := m.Inbox.Items[i].ToolApproval; approval != nil && approval.ID == record.ID {
				approval.ToolCallID = "different-tool-call"
			}
		}
		return nil
	})
	if result.ID != "" || !strings.Contains(result.Reason, "approval identity changed") {
		t.Fatalf("changed tool call: %+v", result)
	}
	requireQueueGatePending(t, f, record)
}

func TestGateDecisionDoesNotReplayNonBoardEvidence(t *testing.T) {
	f, fixture, record := newQueueGateSource(t)
	projectGateSourceModel(t, f, fixture.input)
	scope, err := actiongate.QueueRootScope(f.store.BaseRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	handle, err := openGateApproval(board.ToolApprovalRoute{Path: f.store.BaseRoot, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = handle.close() }()
	dir, err := dialog.DirRead(record.DialogBinding)
	if err != nil {
		t.Fatal(err)
	}
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	if _, err := dialog.Resolve(dir, dialog.Resolved{ID: record.DialogID, Outcome: dialog.OutcomeAllowed, Label: "Allow once", By: dialog.ByBuzz, At: f.env.Now().Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	later := f.env.Now().Add(2 * time.Second)
	auth, err := handle.store.ResolveOwner(record.ID, record.ToolCallID, later)
	if err != nil || auth.Decision != gate.Allow {
		t.Fatalf("Buzz approval: %+v, %v", auth, err)
	}
	f.env.Now = func() time.Time { return later }
	result := decideQueueGateForTest(t, f, record, gateApprovals)
	if result.ID != "" || result.Indeterminate || !strings.Contains(result.Reason, "filtered approval list") {
		t.Fatalf("non-board evidence treated as board replay: %+v", result)
	}
	got, err := handle.store.View(record.ID, later)
	if err != nil || got.Status != actiongate.Approved || got.EvidenceChannel != "buzz" {
		t.Fatalf("non-board evidence changed: %+v, %v", got, err)
	}
}

func TestUnverifiedSourceLosesApprovalRoute(t *testing.T) {
	const id = "g-0123456789abcdef0123456789abcdef"
	const other = "g-1123456789abcdef0123456789abcdef"
	route := board.ToolApprovalRoute{Path: "/fixture/root"}
	var m board.Model
	m.Inbox.Items = []board.OwnerItem{
		{ToolApproval: &board.InboxToolApproval{ID: id, Source: "unverified", Route: &route}},
		{ToolApproval: &board.InboxToolApproval{ID: other, Source: "queue"}},
	}
	bindGateApprovalRoutes(&m, map[string]board.ToolApprovalRoute{id: route, other: route})
	if m.Inbox.Items[0].ToolApproval.Route != nil || m.Inbox.Items[1].ToolApproval.Route == nil {
		t.Fatalf("route binding crossed the source boundary: %+v", m.Inbox.Items)
	}
}

func TestDuplicateApprovalIDHasNoRoute(t *testing.T) {
	const id = "g-0123456789abcdef0123456789abcdef"
	routes := make(map[string]board.ToolApprovalRoute)
	duplicates := make(map[string]bool)
	row := actiongate.Request{ID: id, Status: actiongate.Pending}
	trackGateApprovalRoute(routes, duplicates, row, board.ToolApprovalRoute{Path: "/fixture/one"})
	trackGateApprovalRoute(routes, duplicates, row, board.ToolApprovalRoute{Path: "/fixture/two"})
	row.Status = actiongate.Approved
	trackGateApprovalRoute(routes, duplicates, row, board.ToolApprovalRoute{Path: "/fixture/one"})
	if len(routes) != 0 || !duplicates[id] {
		t.Fatalf("duplicate request retained a decision route: %+v %+v", routes, duplicates)
	}
}

func TestNativeApprovalReadFailureIsUnavailable(t *testing.T) {
	f, fixture := newGateSourceFixture(t)
	home := amqhome.Under(t.TempDir())
	t.Setenv("HOME", filepath.Dir(home))
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := binding.WriteNamed(binding.Binding{Carrier: binding.CarrierNative, Name: "native-binding", Root: f.store.BaseRoot,
		Target: "claude:12345", NativeSession: "native-1", Harness: "claude", BoundAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	prepareGateSourceApproval(t, home, actiongate.RootScope{}, actiongate.NativeActor, "native-1", "native-binding", f.env.Now())
	m := projectGateSourceModel(t, f, fixture.input)
	stateFile := filepath.Join(home, "extensions", "actiongate", "state.json")
	if err := os.Chmod(stateFile, 0o644); err != nil {
		t.Fatal(err)
	}
	err := gateApprovals(t.Context(), &m, f.env.Now())
	if err == nil || m.ToolApprovals.State != "unavailable" || pendingGateItems(m) != 0 {
		t.Fatalf("native read failure: state=%+v err=%v", m.ToolApprovals, err)
	}
}

func TestNativeBindingListFailureIsUnavailable(t *testing.T) {
	f, fixture, record := newQueueGateSource(t)
	path := filepath.Join(t.TempDir(), "binding.json")
	// A regular file at the bindings directory path makes List fail on every
	// platform. A corrupt legacy file alone is deliberately ignored.
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "bindings"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(binding.EnvPath, path)
	m := projectGateSourceModel(t, f, fixture.input)
	err := gateApprovals(t.Context(), &m, f.env.Now())
	if err == nil || m.ToolApprovals.State != "unavailable" || pendingGateItems(m) != 0 {
		t.Fatalf("binding-list failure: state=%+v err=%v", m.ToolApprovals, err)
	}
	requireQueueGatePending(t, f, record)
}
