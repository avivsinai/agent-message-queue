package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestGateSourceHTTPNativeDeny(t *testing.T) {
	gateSourceHTTP(t, true, board.ActionGateDeny)
}

func TestGateDecisionRefusesReplacedApprovalRoot(t *testing.T) {
	path := t.TempDir()
	scope, err := actiongate.QueueRootScope(path, "")
	if err != nil {
		t.Fatal(err)
	}
	rootID, err := fsq.StableTreeIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	handle, err := openGateApproval(board.ToolApprovalRoute{Path: path, Scope: scope, RootID: rootID})
	if err == nil {
		_ = handle.close()
		t.Fatal("a replaced root accepted the old tree identity")
	}
}

func TestGateSourceNativeBindingRequiresExactHarnessSession(t *testing.T) {
	f, fixture := newGateSourceFixture(t)
	home := amqhome.Under(t.TempDir())
	t.Setenv("HOME", filepath.Dir(home))
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := binding.WriteNamed(binding.Binding{Carrier: binding.CarrierNative, Name: "native-binding", Target: "claude:12345",
		Root: f.store.BaseRoot, NativeSession: "native-1", Harness: "claude", BoundAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	record := prepareGateSourceApproval(t, home, actiongate.RootScope{}, actiongate.NativeActor, "another-session", "native-binding", f.env.Now())
	state, err := f.store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	fixture.input.Dir, fixture.input.Now = state.Input.Dir, state.Input.Now
	state, err = f.store.CommitState(t.Context(), board.Acquisition{ProjectID: state.ProjectID, Input: fixture.input})
	if err != nil {
		t.Fatal(err)
	}
	m := state.ProjectFresh(board.DefaultConfig(), f.env.Now(), "test", f.store.Freshness())
	if err := gateApprovals(t.Context(), &m, f.env.Now()); err != nil {
		t.Fatal(err)
	}
	if m.ToolApprovals.State != "empty" || m.ToolApprovals.OutsideBoard != 1 || pendingGateItems(m) != 0 || len(m.ToolApprovals.Records) != 0 {
		t.Fatalf("mismatched native session reached the board: %+v", m.ToolApprovals)
	}
	if record.Actor != actiongate.NativeActor {
		t.Fatalf("fixture actor changed: %+v", record)
	}
}

func pendingGateItems(m board.Model) int {
	count := 0
	for _, item := range m.Inbox.Items {
		if item.ToolApproval != nil {
			count++
		}
	}
	return count
}

func TestGateSourceMembershipAndReadFailuresHideApproval(t *testing.T) {
	f, fixture := newGateSourceFixture(t)
	scope, err := actiongate.QueueRootScope(f.store.BaseRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	fixture.record = prepareGateSourceApproval(t, f.store.BaseRoot, scope, "worker", "harness-1", "negative-binding", f.env.Now())
	state, err := f.store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	fixture.input.Dir, fixture.input.Now = state.Input.Dir, state.Input.Now
	state, err = f.store.CommitState(t.Context(), board.Acquisition{ProjectID: state.ProjectID, Input: fixture.input})
	if err != nil {
		t.Fatal(err)
	}
	m := state.ProjectFresh(board.DefaultConfig(), f.env.Now(), "test", f.store.Freshness())
	if err := gateApprovals(t.Context(), &m, f.env.Now()); err != nil {
		t.Fatal(err)
	}
	if m.ToolApprovals == nil || len(m.ToolApprovals.Records) != 1 || pendingGateItems(m) != 1 {
		t.Fatalf("expected one admitted pending row: items=%d %+v", pendingGateItems(m), m.Inbox.Items)
	}
	state.Input.Results[0].Result.AMQ.Conversations[0].ID = "another-harness"
	m = state.ProjectFresh(board.DefaultConfig(), f.env.Now(), "test", f.store.Freshness())
	if err := gateApprovals(t.Context(), &m, f.env.Now()); err != nil {
		t.Fatal(err)
	}
	if m.ToolApprovals.State != "empty" || m.ToolApprovals.OutsideBoard != 1 || pendingGateItems(m) != 0 {
		t.Fatalf("wrong harness remained exposed: %+v", m.ToolApprovals)
	}
	state.Input.Results[0].Result.AMQ.Conversations[0].ID = "harness-1"
	m = state.ProjectFresh(board.DefaultConfig(), f.env.Now(), "test", f.store.Freshness())
	stateFile := filepath.Join(f.store.BaseRoot, "extensions", "actiongate", "state.json")
	if err := os.Chmod(stateFile, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stateFile, 0o600) })
	if err := gateApprovals(t.Context(), &m, f.env.Now()); err == nil {
		t.Fatal("weak state file was read as valid")
	}
	if m.ToolApprovals.State != "unavailable" || len(m.ToolApprovals.Records) != 0 || pendingGateItems(m) != 0 {
		t.Fatalf("corrupt state exposed controls: %+v", m.ToolApprovals)
	}
}
