package launch

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func seedGhosttyJoinRequest(t *testing.T) (*fakeGhostty, ReconcileRequest, BindingRecord) {
	t.Helper()
	_, fake, request, binding := seedGhosttyJoinBackendRequest(t)
	return fake, request, binding
}

func seedGhosttyJoinBackendRequest(t *testing.T) (*GhosttyBackend, *fakeGhostty, ReconcileRequest, BindingRecord) {
	t.Helper()
	backend, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
	writeGhosttyMissingSeatBinding(t, request, binding)
	if err := fsq.EnsureAgentDirs(request.Root.Base(), "demo-2"); err != nil {
		t.Fatal(err)
	}
	request.Config.Agents = []ProjectAgentConfig{
		{Handle: "claude", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled},
		{Handle: "codex", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled},
		{Handle: "demo-2", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled},
	}
	request.OnLive = map[string]string{"claude": OnLiveKeep, "codex": OnLiveKeep, "demo-2": OnLiveKeep}
	return backend, fake, request, binding
}

// Review finding: a join must preserve the original new-window placement in JSON and the saved binding.
func TestGhosttyJoinUsesSharedJournal(t *testing.T) {
	fake, request, binding := seedGhosttyJoinRequest(t)
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeCreated {
		t.Fatalf("Ghostty join = %+v, %v", result, err)
	}
	updated, err := LoadBinding(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.Resources.Resources) != len(binding.Resources.Resources)+1 || updated.LaunchNonce != binding.LaunchNonce || updated.Revision == "" {
		t.Fatalf("updated binding = %+v", updated)
	}
	if updated.Placement.Effective.Target != PlacementTargetNewWindow || result.Placement.Effective.Target != PlacementTargetNewWindow {
		t.Fatalf("join placement = saved %q, result %q; want %q", updated.Placement.Effective.Target, result.Placement.Effective.Target, PlacementTargetNewWindow)
	}
	if _, err := LoadJournal(request.Root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("join journal remains: %v", err)
	}
	splits := 0
	for _, call := range fake.ops() {
		if call[0] == "split" {
			splits++
		}
	}
	if splits != 2 {
		t.Fatalf("initial layout plus join splits = %d, want 2", splits)
	}
}

func TestGhosttyAddSeatToLeadOnlyMainSplitsDown(t *testing.T) {
	_, fake, request, binding := seedGhosttyJoinBackendRequest(t)
	fake.windows[0].terminals = fake.windows[0].terminals[:1]
	binding.Resources.Resources = slices.DeleteFunc(binding.Resources.Resources, func(resource ResourceIdentity) bool {
		return resource.Agent == "codex"
	})
	binding.Placement.Effective.Layout = PlacementLayoutMain
	request.Config.Layout = LayoutIntent{Type: LayoutMain}
	request.Config.Agents = []ProjectAgentConfig{request.Config.Agents[0], request.Config.Agents[2]}
	delete(request.OnLive, "codex")
	writeGhosttyMissingSeatBinding(t, request, binding)
	before := len(fake.ops())
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeCreated {
		t.Fatalf("add seat = %+v, %v", result, err)
	}
	var splits [][]string
	for _, call := range fake.ops()[before:] {
		if call[0] == "split" {
			splits = append(splits, call)
		}
	}
	if len(splits) != 1 || splits[0][1] != fake.windows[0].terminals[0] || splits[0][3] != "down" {
		t.Fatalf("first follower split = %v, want lead split down", splits)
	}
}

// Review: https://github.com/avivsinai/agent-message-queue/pull/2642#issuecomment-7829056340
// requires a joined Ghostty ticket to retain its binding layout through close.
func TestGhosttyJoinThenClose(t *testing.T) {
	backend, fake, request, _ := seedGhosttyJoinBackendRequest(t)
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("Ghostty join = %+v, %v", result, err)
	}
	fake.unhealthy = true
	closed := CloseLayout(LayoutCloseRequest{
		Root: request.Root, Session: request.Session, ProjectRoot: request.ProjectRoot,
		Backends:     map[string]Backend{LauncherGhostty: backend},
		CheckRuntime: func(*fsq.DeliveryRoot, []LayoutCloseTarget) (string, string, error) { return "", "", nil },
	})
	if closed.ExitCode != 0 {
		remedy := ""
		if closed.Remedy != nil {
			remedy = *closed.Remedy
		}
		t.Fatalf("close after Ghostty join = %+v, remedy %q", closed, remedy)
	}
}

// Review: https://github.com/avivsinai/agent-message-queue/pull/2642#issuecomment-7829056340
// requires exited-seat recovery to accept the joined ticket's layout anchor.
func TestGhosttyJoinThenRecover(t *testing.T) {
	fixture := joinGhosttyCoder(t)
	fixture.closeSeatTerminal(t, "coder")
	fixture.markSeatProcessExited(t, "coder")
	result, err := Reconcile(fixture.request)
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeRecovered {
		t.Fatalf("recovery after Ghostty join = %+v, %v", result, err)
	}
}

func joinGhosttyCoder(t *testing.T) *ghosttyRecoveryFixture {
	t.Helper()
	fixture := newGhosttyRecoveryFixture(t, "lead")
	if err := fsq.EnsureAgentDirs(fixture.request.Root.Base(), "coder"); err != nil {
		t.Fatal(err)
	}
	fixture.request.Config.Agents = append(fixture.request.Config.Agents, ProjectAgentConfig{
		Handle: "coder", Adapter: ClaudeProvider, Command: []string{ClaudeProvider}, ResumePolicy: ResumeEnabled,
	})
	fixture.request.OnLive = map[string]string{"lead": OnLiveKeep, "coder": OnLiveKeep}
	saved := fixture.backend.run
	fixture.backend.run = fixture.fake.run
	result, err := Reconcile(fixture.request)
	fixture.backend.run = saved
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeCreated {
		t.Fatalf("join = %+v, %v", result, err)
	}
	fixture.request.OnLive = nil
	fixture.acknowledge(t, "coder")
	conversation, err := LoadConversation(fixture.request.Root, "coder")
	if err != nil {
		t.Fatal(err)
	}
	prior := fixture.request.CheckSeatRuntime
	fixture.request.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		if ticket.Handle == "coder" && state != SeatExited {
			if ticket.ConversationID != conversation.Identity.ID {
				t.Errorf("coder runtime check used another conversation")
			}
			return "confirmed-runtime-report", nil
		}
		return prior(ticket, state)
	}
	return fixture
}

// Review: https://github.com/avivsinai/agent-message-queue/pull/2642#issuecomment-7826187029
// requires one new Ghostty seat per launch and refusal rows for every extra seat.
func TestGhosttyJoinPreviewRefusesEveryExtraSeat(t *testing.T) {
	_, request, _ := seedGhosttyJoinRequest(t)
	request.Config.Agents = append(request.Config.Agents, ProjectAgentConfig{Handle: "demo-3", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled})
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 6 || result.Reason != PlacementUnsupportedReason {
		t.Fatalf("multi-seat join = %+v, %v", result, err)
	}
	if !strings.Contains(result.Remedy, "Ghostty adds one seat per launch") {
		t.Fatalf("multi-seat remedy = %q", result.Remedy)
	}
	refused := 0
	for _, seat := range result.Seats {
		if seat.Handle == "demo-2" || seat.Handle == "demo-3" {
			if seat.Decision != SeatRefused || seat.ReasonCode != PlacementUnsupportedReason {
				t.Fatalf("created seat was not marked refused: %+v", seat)
			}
			refused++
		}
	}
	if refused != 2 {
		t.Fatalf("refused created seats = %d, want 2: %+v", refused, result.Seats)
	}
}

// Review: https://github.com/avivsinai/agent-message-queue/pull/2642#issuecomment-7828942991
// reports that an explicit placement needs its own remedy, not one-seat advice.
func TestGhosttyJoinExplicitPlacementRemedy(t *testing.T) {
	_, request, _ := seedGhosttyJoinRequest(t)
	request.Placement = &Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutColumns}
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 6 || result.Reason != PlacementUnsupportedReason {
		t.Fatalf("explicit-placement join = %+v, %v", result, err)
	}
	want := "remove --placement if you passed it"
	if !strings.Contains(result.Remedy, want) || !strings.Contains(result.Remedy, "amq launch close --session "+request.Session) || strings.Contains(result.Remedy, "declare one new seat") {
		t.Fatalf("explicit-placement remedy = %q", result.Remedy)
	}
}

// Review: https://github.com/avivsinai/agent-message-queue/pull/2642#issuecomment-7828942991
// requires declaration placements to get a working remedy without losing the multi-seat rule.
func TestGhosttyJoinDeclaredPlacementRemedy(t *testing.T) {
	for _, extraSeat := range []bool{false, true} {
		t.Run(map[bool]string{false: "one missing seat", true: "two missing seats"}[extraSeat], func(t *testing.T) {
			_, request, _ := seedGhosttyJoinRequest(t)
			if extraSeat {
				request.Config.Agents = append(request.Config.Agents, ProjectAgentConfig{Handle: "demo-3", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled})
			}
			request.Placement = &Placement{Layout: PlacementLayoutMain}
			result, err := Reconcile(request)
			if err != nil || result.AggregateCode != 6 || result.Reason != PlacementUnsupportedReason {
				t.Fatalf("declared-placement join = %+v, %v", result, err)
			}
			if strings.Contains(result.Remedy, "without --placement") {
				t.Fatalf("declared-placement remedy loops on an unused flag: %q", result.Remedy)
			}
			if extraSeat {
				if !strings.Contains(result.Remedy, "Ghostty adds one seat per launch") {
					t.Fatalf("multi-seat remedy = %q", result.Remedy)
				}
			} else if !strings.Contains(result.Remedy, "amq launch close --session "+request.Session) {
				t.Fatalf("declared-placement remedy = %q", result.Remedy)
			}
		})
	}
}

// Review: https://github.com/avivsinai/agent-message-queue/pull/2642#issuecomment-7826187029
// requires a recorded split to avoid a second dispatch on retry.
func TestGhosttyJoinRetryRequiresAcknowledgementOrTerminalClose(t *testing.T) {
	for _, acknowledged := range []bool{false, true} {
		t.Run(map[bool]string{false: "unacknowledged", true: "acknowledged"}[acknowledged], func(t *testing.T) {
			fake, request, _ := seedGhosttyJoinRequest(t)
			request.CrashHook = func(stage string) error {
				if stage == "join_delta_written:demo-2" {
					return errors.New("injected crash after join delta")
				}
				return nil
			}
			if _, err := Reconcile(request); err == nil {
				t.Fatal("join did not stop at the durable delta")
			}
			request.CrashHook = nil
			if acknowledged {
				acknowledgeGhosttyJoinTicket(t, request.Root, "demo-2")
			}
			result, err := Reconcile(request)
			splits, inputs := 0, 0
			for _, call := range fake.ops() {
				if call[0] == "split" {
					splits++
				}
				if call[0] == "input-text" && len(call) > 2 && strings.Contains(call[2], "demo-2") {
					inputs++
				}
			}
			if splits != 2 || inputs > 1 {
				t.Fatalf("retry splits=%d new-seat inputs=%d", splits, inputs)
			}
			if acknowledged {
				if err != nil || result.AggregateCode != 0 {
					t.Fatalf("acknowledged retry = %+v, %v", result, err)
				}
			} else if err != nil || result.AggregateCode != 6 || !strings.Contains(result.Reason, "close Ghostty terminal") {
				t.Fatalf("unacknowledged retry = %+v, %v", result, err)
			}
		})
	}
}

// Review: https://github.com/avivsinai/agent-message-queue/pull/2642#issuecomment-7829056340
// requires every post-pending ticket without holder proof to refuse a reopen.
func TestGhosttyJoinRetryRefusesClosedAcknowledgedTerminalWithoutHolder(t *testing.T) {
	for _, state := range []ExecutionState{ExecutionAcknowledged, ExecutionSpawnAttempted, ExecutionIdentityAcquired} {
		t.Run(string(state), func(t *testing.T) {
			fake, request, _ := seedGhosttyJoinRequest(t)
			if state == ExecutionIdentityAcquired {
				request.Config.Agents[2].Adapter = "cursor"
				request.Config.Agents[2].Command = []string{"cursor"}
				request.Adapters["cursor"] = reconcileAdapter{name: CursorProvider, mode: AdapterModeCapture, available: true, preSpawnAcquire: true}
			} else {
				request.Config.Agents[2].Adapter = "acp"
				request.Config.Agents[2].Command = []string{"acp"}
				request.Config.Agents[2].ResumePolicy = ResumeFresh
				request.Adapters["acp"] = reconcileAdapter{name: ACPProvider, mode: AdapterModeUnsupported, available: true}
			}
			request.CrashHook = func(stage string) error {
				if stage == "backend_created" {
					return errors.New("injected crash before binding commit")
				}
				return nil
			}
			if _, err := Reconcile(request); err == nil || !strings.Contains(err.Error(), "injected crash") {
				t.Fatalf("join did not reach backend creation: %v", err)
			}
			request.CrashHook = nil
			if state == ExecutionAcknowledged {
				acknowledgeGhosttyJoinTicket(t, request.Root, "demo-2")
			} else {
				setGhosttyJoinTicketState(t, request.Root, "demo-2", state)
			}
			fake.mu.Lock()
			fake.windows[0].terminals = fake.windows[0].terminals[:len(fake.windows[0].terminals)-1]
			fake.mu.Unlock()
			result, err := Reconcile(request)
			if err != nil || result.AggregateCode != 6 || !strings.Contains(result.Reason, "no holder proof") || !strings.Contains(result.Reason, "close this team's tab") {
				t.Fatalf("retry without holder proof = %+v, %v", result, err)
			}
			splits, inputs := 0, 0
			for _, call := range fake.ops() {
				if call[0] == "split" {
					splits++
				}
				if call[0] == "input-text" && len(call) > 2 && strings.Contains(call[2], "demo-2") {
					inputs++
				}
			}
			if splits != 2 || inputs != 1 {
				t.Fatalf("retry splits=%d new-seat inputs=%d, want 2 and 1", splits, inputs)
			}
			ticket, loadErr := LoadExecutionTicket(request.Root, "demo-2")
			if loadErr != nil || ticket.State != state {
				t.Fatalf("ticket state was rewritten: %+v, %v", ticket, loadErr)
			}
			if state == ExecutionIdentityAcquired && (ticket.ConversationID == "" || len(ticket.EvidenceRefs) != 1) {
				t.Fatalf("acquired identity was cleared: %+v", ticket)
			}
		})
	}
}

// Review: https://github.com/avivsinai/agent-message-queue/pull/2642#issuecomment-7826187029
// requires stale-holder proof before reopening a recorded terminal.
func TestGhosttyJoinRetryRequiresStaleHolderBeforeReopening(t *testing.T) {
	for _, test := range []struct {
		name       string
		state      ExecutionState
		stale      bool
		wantCode   int
		wantSplits int
		wantInputs int
	}{
		{name: "live acknowledged holder", state: ExecutionAcknowledged, wantCode: 6, wantSplits: 2, wantInputs: 1},
		{name: "live spawn-attempted holder", state: ExecutionSpawnAttempted, wantCode: 6, wantSplits: 2, wantInputs: 1},
		{name: "stale acknowledged holder", state: ExecutionAcknowledged, stale: true, wantCode: 0, wantSplits: 3, wantInputs: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake, request, _ := seedGhosttyJoinRequest(t)
			request.CrashHook = func(stage string) error {
				if stage == "backend_created" {
					return errors.New("injected crash before binding commit")
				}
				return nil
			}
			if _, err := Reconcile(request); err == nil {
				t.Fatal("join did not stop after backend creation")
			}
			request.CrashHook = nil
			recordGhosttyJoinHolder(t, request.Root, "demo-2", test.state, test.stale)
			fake.mu.Lock()
			fake.windows[0].terminals = fake.windows[0].terminals[:len(fake.windows[0].terminals)-1]
			fake.mu.Unlock()
			result, err := Reconcile(request)
			if err != nil || result.AggregateCode != test.wantCode {
				t.Fatalf("holder retry = %+v, %v", result, err)
			}
			if test.wantCode != 0 && !strings.Contains(result.Reason, "not proven gone") {
				t.Fatalf("live holder refusal lacks process evidence: %q", result.Reason)
			}
			splits, inputs := 0, 0
			for _, call := range fake.ops() {
				if call[0] == "split" {
					splits++
				}
				if call[0] == "input-text" && len(call) > 2 && strings.Contains(call[2], "demo-2") {
					inputs++
				}
			}
			if splits != test.wantSplits || inputs != test.wantInputs {
				t.Fatalf("holder retry splits=%d inputs=%d, want %d and %d", splits, inputs, test.wantSplits, test.wantInputs)
			}
			if test.wantCode != 0 {
				ticket, loadErr := LoadExecutionTicket(request.Root, "demo-2")
				if loadErr != nil || ticket.State != test.state || ticket.SeatExecHolder() == nil {
					t.Fatalf("live holder ticket was rewritten: %+v, %v", ticket, loadErr)
				}
			}
		})
	}
}

// Review: https://github.com/avivsinai/agent-message-queue/pull/2642#issuecomment-7829056340
// requires a stale-holder reopen to reset an acknowledged Codex ticket to pending.
func TestGhosttyJoinRetryRearmsAcknowledgedCodexPreSpawn(t *testing.T) {
	request, ticket := seedGhosttyCodexReopen(t)
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("stale Codex reopen = %+v, %v", result, err)
	}
	after, err := LoadExecutionTicket(request.Root, ticket.Handle)
	if err != nil || after.State != ExecutionPending || after.SeatExecHolder() != nil {
		t.Fatalf("Codex ticket was adopted without a new dispatch: %+v, %v", after, err)
	}
}

func seedGhosttyCodexReopen(t *testing.T) (ReconcileRequest, ExecutionTicket) {
	t.Helper()
	fake, request, _ := seedGhosttyJoinRequest(t)
	_, provider := testExecutable(t, "codex")
	request.Config.Agents[2].Adapter = provider
	request.Config.Agents[2].Command = []string{provider}
	request.Config.RecoverExitedSeats = true
	request.Adapters[provider] = ghosttyCodexJoinAdapter{CodexAdapter: NewCodexAdapter(provider), socket: request.ProjectRoot + "/daemon.sock"}
	request.CrashHook = func(stage string) error {
		if stage == "backend_created" {
			return errors.New("injected crash before binding commit")
		}
		return nil
	}
	if _, err := Reconcile(request); err == nil || !strings.Contains(err.Error(), "injected crash") {
		t.Fatalf("join did not reach backend creation: %v", err)
	}
	request.CrashHook = nil
	ticket, err := LoadExecutionTicket(request.Root, "demo-2")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireLease(request.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(ticket.Handle); err != nil {
		t.Fatal(err)
	}
	if err := WriteConversation(request.Root, lease, ConversationRecord{
		Version: ConversationVersion, Handle: ticket.Handle, State: CapturePending,
		ProviderVersion: CodexDaemonMinimumVersion, LaunchNonce: ticket.LaunchNonce,
	}); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	envelope := ExecutionEnvelope{
		Cwd: ticket.Cwd, AMQExecutable: request.AMQPath, ProviderExecutable: ticket.ProviderExecutable,
		TargetArgv: ticket.TargetArgv, Execution: ticket.Execution, RecordIdentity: func(ExecutionTicket) error { return nil },
	}
	prepared, err := prepareExecution(request.Root, ticket.Handle, ticket.LaunchNonce, envelope, &countingProviderAcquirer{id: testConversationID}, nil, nil)
	if err != nil || prepared.State != ExecutionAcknowledged || prepared.SeatExecHolder() == nil {
		t.Fatalf("prepare Codex join ticket = %+v, %v", prepared, err)
	}
	prepared.GhosttySeat.Holder.PID = 1 << 30
	lease, err = AcquireLease(request.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(ticket.Handle); err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(request.Root, lease, prepared); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.windows[0].terminals = fake.windows[0].terminals[:len(fake.windows[0].terminals)-1]
	fake.mu.Unlock()
	return request, ticket
}

type ghosttyCodexJoinAdapter struct {
	*CodexAdapter
	socket string
}

func (ghosttyCodexJoinAdapter) Capabilities(context.Context) AdapterCapabilities {
	return AdapterCapabilities{
		Provider: CodexProvider, Mode: AdapterModeCapture, Available: true, ProviderVersion: CodexDaemonMinimumVersion,
		Fresh: true, Resume: true, Capture: true, PreSpawnAcquire: true,
	}
}

func (adapter ghosttyCodexJoinAdapter) PlanFresh(request PlanRequest) (AgentPlan, error) {
	return adapter.PlanFreshDaemon(request, adapter.socket)
}

func setGhosttyJoinTicketState(t *testing.T, root *fsq.DeliveryRoot, handle string, state ExecutionState) {
	t.Helper()
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil {
		t.Fatal(err)
	}
	ticket.State = state
	ticket.Reason = string(state)
	if state == ExecutionIdentityAcquired {
		ticket.ConversationID = testConversationID
		ticket.EvidenceRefs = []string{"sha256:" + strings.Repeat("a", 64)}
	}
	lease, err := AcquireLease(root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

func recordGhosttyJoinHolder(t *testing.T, root *fsq.DeliveryRoot, handle string, state ExecutionState, stale bool) {
	t.Helper()
	acknowledgeGhosttyJoinTicket(t, root, handle)
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if stale {
		holder.PID = 1 << 30
	}
	ticket.State = state
	if state == ExecutionSpawnAttempted {
		ticket.Reason = "spawn_attempted"
	}
	ticket.GhosttySeat.Holder = &holder
	lease, err := AcquireLease(root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

func acknowledgeGhosttyJoinTicket(t *testing.T, root *fsq.DeliveryRoot, handle string) {
	t.Helper()
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireLease(root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	ticket.State, ticket.Reason = ExecutionAcknowledged, "child_spawn_acknowledged"
	if err := WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := WriteConversation(root, lease, ConversationRecord{Version: ConversationVersion, Handle: handle, State: CapturePending, LaunchNonce: ticket.LaunchNonce}); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

// Review: https://github.com/avivsinai/agent-message-queue/pull/2642#issuecomment-7826187029
// requires generation probe errors and missing tokens to remain unknown.
func TestGhosttyInspectOnlyProvenGenerationChangeIsAbsent(t *testing.T) {
	for _, test := range []struct {
		name           string
		probeError     bool
		missingToken   bool
		changed        bool
		want           InspectStatus
		actionRequired bool
	}{
		{name: "probe error", probeError: true, want: InspectUnknown, actionRequired: true},
		{name: "missing generation token", missingToken: true, want: InspectUnknown, actionRequired: true},
		{name: "proven generation change", changed: true, want: InspectAbsent},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend, fake := newFakeGhosttyBackend(t)
			project := t.TempDir()
			root := tmuxTestRoot(t, "claude", "codex")
			created, err := backend.Create(CreateRequest{ProjectRoot: project, Session: "demo", Plan: ghosttyTestPlan(project, "019c5a10-75d8-7eef-8db7-5ee77f70e7a5"), AMQPath: writeGhosttySleepAMQ(t), Root: root})
			if err != nil {
				t.Fatal(err)
			}
			binding := created.Binding
			if test.missingToken {
				binding.Resources.Resources = slices.DeleteFunc(binding.Resources.Resources, func(resource ResourceIdentity) bool {
					return strings.HasPrefix(resource.OpaqueID, closeGenerationPrefix)
				})
			}
			if test.probeError {
				fake.fail = "app-generation"
			}
			if test.changed {
				fake.generation = "732:1700000001.125"
			}
			inspected, err := backend.inspect(t.Context(), binding)
			if err != nil || inspected.Status != test.want || inspected.ActionRequired != test.actionRequired {
				t.Fatalf("inspect = %+v, %v; want status %s action %t", inspected, err, test.want, test.actionRequired)
			}
		})
	}
}
