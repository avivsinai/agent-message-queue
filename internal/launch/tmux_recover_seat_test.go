//go:build darwin || linux

package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
)

// Recovery review 5g3f: a retained job could be focused after exit, while a
// healthy mixed layout could be refused for lacking a provider runtime report.
func TestExplicitLaunchRecoversRetainedSeats(t *testing.T) {
	for _, tc := range []struct {
		name      string
		dead      []string
		fault     string
		wantCalls []string
		reason    string
	}{
		{"healthy layout needs no runtime report", nil, "unavailable runtime", nil, ""},
		{"one dead next to a live capture seat", []string{"first"}, "", []string{"%0"}, ""},
		{"two dead in declaration order", []string{"first", "second"}, "", []string{"%0", "%1"}, ""},
		{"live shell beside dead seat", []string{"first"}, "foreign shell", nil, "live pane does not contain"},
		{"missing pane", []string{"first"}, "missing pane", nil, "bound pane %0"},
		{"different generation", []string{"first"}, "wrong nonce", nil, "generation or server differs"},
		{"different seat marker", []string{"first"}, "wrong marker", nil, "cannot be verified"},
		{"old wake alive", []string{"first"}, "old wake", nil, "previous wake is valid"},
		{"holder still alive", []string{"first"}, "live holder", nil, "exec is not proven stale"},
		{"conversation not ready", []string{"first"}, "stale conversation", nil, "saved conversation differs"},
		{"second dispatch refused", []string{"first", "second"}, "refused dispatch", []string{"%0", "%1"}, "did not confirm dispatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRetainedFleet(t, tc.dead, tc.fault)
			_, _, _, proceed, err := chooseReconcileBackend(&f.req, f.lease, f.agents, f.binding, true, false, true, &f.result, new(bool))
			if proceed || err != nil {
				t.Fatalf("proceed %v, error %v", proceed, err)
			}
			if !slices.Equal(f.dispatches, tc.wantCalls) {
				t.Fatalf("dispatches %v, want %v (reason %v)", f.dispatches, tc.wantCalls, f.result.Reason)
			}
			if tc.reason != "" {
				if f.focused || f.result.Outcome != OutcomeActionRequired || !strings.Contains(f.result.Reason, tc.reason) {
					t.Fatalf("focused %v, result %+v, want %q", f.focused, f.result, tc.reason)
				}
				if tc.fault == "refused dispatch" {
					first, second := f.result.Agents[0], f.result.Agents[1]
					if first.RecoveredPane != "%0" || second.ConversationDisposition != DispositionActionRequired || second.DebugDetail != "raw tmux command" || strings.Contains(f.result.Reason, "raw tmux") {
						t.Fatalf("partial recovery: %+v", f.result)
					}
				}
				return
			}
			wantOutcome := OutcomeRecovered
			if len(tc.dead) == 0 {
				wantOutcome = OutcomeAttached
			}
			if f.result.Outcome != wantOutcome || f.focused != (wantOutcome == OutcomeAttached) {
				t.Fatalf("focused %v, result %+v", f.focused, f.result)
			}
			binding, err := LoadBinding(f.req.Root)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range f.result.Agents {
				if !slices.Contains(tc.dead, row.Handle) {
					continue
				}
				if row.RecoveredPane == "" || row.ResumedID == "" {
					t.Fatalf("missing recovery: %+v", row)
				}
				// A recovered ticket has its own nonce; only the recorded layout
				// ties the seat to its binding.
				ticket, err := LoadExecutionTicket(f.req.Root, row.Handle)
				if err != nil {
					t.Fatal(err)
				}
				if layout, resource := ticket.SeatLayout(); layout != binding.LaunchNonce || resource != tmuxPaneResource(row.RecoveredPane) ||
					ticket.LaunchNonce == binding.LaunchNonce || ticket.LaunchNonce == binding.EffectiveGeneration() {
					t.Fatalf("recovered ticket nonce %s layout %s resource %s, binding %+v", ticket.LaunchNonce, layout, resource, binding)
				}
			}
		})
	}
}

// In review case c6, a failed dispatch followed by a neighbor's exit made
// the saved comparison reject both seats on every subsequent launch.
func TestRecoveryAfterNeighborExits(t *testing.T) {
	for _, phase := range []string{"before dispatch", "after dispatch", "consumed without replacement"} {
		t.Run(phase, func(t *testing.T) {
			f := newRetainedFleet(t, []string{"first"}, phase)
			run := func() ReconcileResult {
				t.Helper()
				result := ReconcileResult{Agents: slices.Clone(f.result.Agents), SemanticDigest: f.result.SemanticDigest}
				_, _, _, _, err := chooseReconcileBackend(&f.req, f.lease, f.agents, f.binding, true, false, true, &result, new(bool))
				if err != nil {
					t.Fatal(err)
				}
				if err := f.lease.Release(); err != nil {
					t.Fatal(err)
				}
				return result
			}
			if r := run(); r.Outcome != OutcomeActionRequired {
				t.Fatalf("lost dispatch result: %+v", r)
			}
			if phase == "after dispatch" {
				_, err := f.backend.seatView(f.req.Context, "%0")
				if err != nil {
					t.Fatal(err)
				}
			}
			f.panes["%1"].dead, f.panes["%1"].deadTime = true, "234"
			f.fault = ""
			next := func() ReconcileResult {
				nonce, err := generateNonce()
				if err != nil {
					t.Fatal(err)
				}
				f.lease = f.lock(nonce, []string{"first", "second", "observer"})
				return run()
			}
			r := next()
			if phase == "consumed without replacement" {
				want := "tmux -S " + shellQuote(f.backend.socketPath()) + " kill-session -t =trial"
				reason := r.Agents[0].Reason
				if r.Outcome != OutcomeActionRequired || !strings.Contains(reason, want) || !strings.Contains(reason, "this ends the live seats") || !strings.Contains(reason, "amq launch --session collab") {
					t.Fatalf("missing owner recovery command or cost: %s", reason)
				}
				return
			}
			if phase == "after dispatch" {
				if r.Outcome != OutcomeActionRequired || !strings.Contains(r.Reason, "neighbor second: pane %1 exited at 234") || r.Agents[1].Reason != "dead; waits for first to be recovered first" {
					t.Fatalf("neighbor exit not reported: %+v", r)
				}
				ticket, err := LoadExecutionTicket(f.req.Root, "first")
				if err != nil || ticket.RecoveryAttempt != nil || ticket.RecoveryIssue == nil || ticket.RecoveryIssue.Detail != r.Agents[0].Reason {
					t.Fatalf("missing terminal recovery outcome: issue %+v, attempt %+v, error %v", ticket.RecoveryIssue, ticket.RecoveryAttempt, err)
				}
				r = next()
			}
			if r.Outcome != OutcomeRecovered || r.Agents[1].RecoveredPane != "%1" {
				t.Fatalf("subsequent launch: %s (%s)", r.Outcome, r.Reason)
			}
			want := []string{"%0", "%1"}
			if phase == "before dispatch" {
				want = []string{"%0", "%0", "%1"}
			}
			if !slices.Equal(f.dispatches, want) {
				t.Fatalf("dispatches %v, want %v", f.dispatches, want)
			}
		})
	}
}

// agent-message-queue-knmm / gate review of PR 1879 / round 2 gate
// finding: a recorded tmux recovery refusal retains its reported outcome;
// fresh planned seats without a recovered pane were not attempted.
func TestTmuxRecoveryRefusalRetainsActionRequired(t *testing.T) {
	f := newRetainedFleet(t, []string{"first"}, "")
	f.req.Config.Agents[2].ResumePolicy = ResumeFresh
	delete(f.panes, "%1")
	if err := f.lease.Release(); err != nil {
		t.Fatal(err)
	}
	result, err := Reconcile(f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reason != "seat second: pane %1 cannot be verified" || len(result.Agents) != 3 {
		t.Fatalf("recovery result=%#v", result)
	}
	for i, want := range []ConversationDisposition{DispositionNotAttempted, DispositionActionRequired, DispositionNotAttempted} {
		if result.Agents[i].ConversationDisposition != want {
			t.Errorf("row %d disposition=%q want %q; full row=%#v", i, result.Agents[i].ConversationDisposition, want, result.Agents[i])
		}
	}
}

// The no-target review row compares the ordinary unknown-layout result.
func TestHealthyUnknownLayoutIgnoresRecoveryOptIn(t *testing.T) {
	f := newRetainedFleet(t, nil, "unknown layout")
	var results []ReconcileResult
	for _, on := range []bool{false, true} {
		f.req.Config.RecoverExitedSeats = on
		r := ReconcileResult{Agents: slices.Clone(f.result.Agents)}
		_, _, _, _, err := chooseReconcileBackend(&f.req, f.lease, f.agents, f.binding, true, false, true, &r, new(bool))
		if err != nil {
			t.Fatal(err)
		}
		results = append(results, r)
	}
	if results[0].Reason != "inspect_unknown" || !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("off %+v, on %+v", results[0], results[1])
	}
}

type retainedFleet struct {
	t               *testing.T
	req             ReconcileRequest
	binding         BindingRecord
	agents          []plannedAgent
	handles         []string
	backend         *TmuxBackend
	result          ReconcileResult
	lease           *Lease
	holder          HolderIdentity
	panes           map[string]*tmuxSeatView
	dispatches      []string
	fault, spawning string
	focused         bool
	codexExecutable string
}

func newRetainedFleet(t *testing.T, dead []string, fault string, firstProvider ...string) *retainedFleet {
	t.Helper()
	req := reconcileFixture(t, &reconcileBackend{name: LauncherTMux})
	holder, err := HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	f := &retainedFleet{t: t, req: req, holder: holder, panes: make(map[string]*tmuxSeatView), fault: fault, backend: NewTmuxBackend("tmux")}
	// Independent review of #2628: the caller's TMUX must not select the live-client branch.
	f.backend.getenv = func(string) string { return "" }
	f.backend.run = f.run
	f.backend.socketName = "test"
	f.req.Context = context.Background()
	// This fixture drives the terminal focus seam; the CLI must declare that fact.
	f.req.Interactive = true
	f.req.Config.RecoverExitedSeats = true
	f.req.Config.Agents = nil
	f.req.Adapters = map[string]HarnessAdapter{}
	f.req.AMQPath, err = os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f.backend.binary = f.req.AMQPath
	f.backend.hostname = func() (string, error) { return f.req.HostIdentity, nil }
	f.backend.focus = func(context.Context, string) error { f.focused = true; return nil }
	f.req.Backends[LauncherTMux] = f.backend
	f.result.SemanticDigest, err = digestCanonical("authorized resume")
	if err != nil {
		t.Fatal(err)
	}
	f.binding = BindingRecord{
		Version: BindingVersion, Backend: LauncherTMux, Profile: TmuxProfile().Identity(),
		HostIdentity: f.req.HostIdentity, InstanceIdentity: "tmux-socket:" + f.backend.socketPath(), LaunchNonce: testLaunchNonce,
		Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{
			{OpaqueID: tmuxSessionResource("$1", "trial")}, {OpaqueID: tmuxEpochPrefix + strconv.Itoa(holder.PID)},
		}},
	}
	handles := []string{"first", "second", "observer"}
	f.handles = handles
	initial := f.lock(testLaunchNonce, handles)
	for i, h := range handles {
		provider, mode := PiProvider, AdapterModeMint
		if h == "observer" {
			provider, mode = CursorProvider, AdapterModeCapture
		}
		if i == 0 && len(firstProvider) > 0 {
			provider, mode = firstProvider[0], AdapterModeCapture
			if provider == GrokProvider {
				mode = AdapterModeMint
			}
		}
		preSpawn := i == 0 && len(firstProvider) > 0 && (provider == AgyProvider || provider == CursorProvider)
		pane := fmt.Sprintf("%%%d", i)
		f.binding.Resources.Resources = append(f.binding.Resources.Resources, ResourceIdentity{OpaqueID: tmuxPaneResource(pane), Agent: h})
		f.req.Config.Agents = append(f.req.Config.Agents, ProjectAgentConfig{Handle: h, Adapter: provider, Command: []string{provider}, ResumePolicy: ResumeEnabled})
		f.req.Adapters[provider] = reconcileAdapter{name: provider, mode: mode, available: true}
		id, err := generateNonce()
		if err != nil {
			t.Fatal(err)
		}
		record := ConversationRecord{
			Version: ConversationVersion, Handle: h, State: CaptureReady, LaunchNonce: testLaunchNonce,
			Identity: ConversationIdentity{Provider: provider, ID: id},
			ExecutionEvidence: &ConversationExecutionEvidence{Backend: LauncherTMux, Profile: f.binding.Profile,
				Outcome: OutcomeCreated, LaunchNonce: testLaunchNonce, ConversationID: id},
		}
		if fault == "stale conversation" && i == 0 {
			record.State, record.Reason = CaptureStale, "session expired"
		}
		if err := WriteConversation(f.req.Root, initial, record); err != nil {
			t.Fatal(err)
		}
		argv := []string{f.req.AMQPath}
		var dynamic []DynamicArg
		if preSpawn {
			argv = append(argv, id)
			dynamic = []DynamicArg{{Index: 1, Kind: DynamicArgConversationID}}
		}
		providerVersion := ""
		if preSpawn {
			providerVersion = "1.0.0"
		}
		a := plannedAgent{index: i, record: record, adapter: reconcileAdapter{name: provider, mode: mode, available: true}, providerVersion: providerVersion,
			plan: AgentPlan{Handle: h, Cwd: req.ProjectRoot, Argv: argv, LaunchNonce: testLaunchNonce,
				AdapterMode: mode, ConversationID: id, DynamicArgv: dynamic},
		}
		if i == 0 && provider == CodexProvider {
			_, codexExecutable := testExecutable(t, CodexProvider)
			f.codexExecutable = codexExecutable
			plan, err := NewCodexAdapter(codexExecutable).PlanResume(ResumeRequest{PlanRequest: PlanRequest{Handle: h,
				AMQExecutable: f.req.AMQPath, SessionRoot: req.Root.Base(), ProjectRoot: req.ProjectRoot, Cwd: req.ProjectRoot,
				LaunchNonce: testLaunchNonce, ResumePolicy: ResumeEnabled}, Conversation: record.Identity})
			if err != nil {
				t.Fatal(err)
			}
			a.plan, a.providerVersion = plan, codexCaptureVerifiedVersion
		}
		f.agents = append(f.agents, a)
		f.result.Agents = append(f.result.Agents, AgentReconcileResult{Handle: h, ConversationDisposition: DispositionResumed})
		ticketAgent := a
		if preSpawn {
			ticketAgent.plan.ConversationID = ""
			ticketAgent.plan.PreSpawnAcquire = true
			ticketAgent.plan.Argv = slices.Clone(ticketAgent.plan.Argv)
			ticketAgent.plan.Argv[1] = preSpawnConversationPlaceholder
		}
		if err := writeTicketsForAttempt(f.req, initial, []plannedAgent{ticketAgent}, f.req.AMQPath, LauncherTMux, f.binding.Profile, nil); err != nil {
			t.Fatal(err)
		}
		v := &tmuxSeatView{session: "$1", window: "@1", pane: pane, handle: h, layout: testLaunchNonce, generation: testLaunchNonce, epoch: "1", serverPID: holder.PID, panePID: holder.PID, dead: slices.Contains(dead, h)}
		exec := holder
		if v.dead {
			v.deadTime = "123"
			if fault != "live holder" {
				exec.PID = 2147483647
			}
		}
		if h == "second" && (fault == "before dispatch" || fault == "after dispatch") {
			exec.PID = 2147483646
			v.panePID = exec.PID
			original := inspectProcess
			inspectProcess = func(pid int) processInfo {
				if pid == exec.PID {
					return processInfo{PID: pid, Running: !v.dead, StartToken: exec.ProcessStart, BootID: exec.BootID}
				}
				return original(pid)
			}
			t.Cleanup(func() { inspectProcess = original })
		}
		initial = f.acknowledge(initial, v, exec)
		if i == 0 && fault == "wrong nonce" {
			v.generation = testConversationID
		}
		if i == 0 && fault == "wrong marker" {
			v.handle = "other"
		}
		if h == "observer" && fault == "foreign shell" {
			v.panePID = 2147483647
		}
		f.panes[pane] = v
	}
	if err := WriteBinding(req.Root, initial, f.binding); err != nil {
		t.Fatal(err)
	}
	if err := initial.Release(); err != nil {
		t.Fatal(err)
	}
	f.lease = f.lock(testConversationID, handles)
	t.Cleanup(func() {
		if err := f.lease.Release(); err != nil {
			t.Error(err)
		}
	})
	if f.codexExecutable != "" {
		// The fixture's live provider is the AMQ test binary (os.Getpid), so a
		// live replacement would never satisfy captureProviderExecConfirmed.
		// Supply the real non-AMQ Codex image so the live confirmation passes.
		oldExecutable := readProcessExecutable
		readProcessExecutable = func(pid int) (string, error) {
			if pid == f.holder.PID {
				return f.codexExecutable, nil
			}
			return oldExecutable(pid)
		}
		t.Cleanup(func() { readProcessExecutable = oldExecutable })
	}
	f.req.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		if fault == "unavailable runtime" {
			return "", errors.New("runtime report unavailable")
		}
		if fault == "old wake" && state == SeatExited {
			return "", errors.New("previous wake is valid")
		}
		if ticket.Provider == CursorProvider && state != SeatLiveNeighbor {
			return "", errors.New("unavailable replacement evidence")
		}
		return "wake/" + ticket.LaunchNonce, nil
	}
	return f
}

func (f *retainedFleet) lock(nonce string, handles []string) *Lease {
	f.t.Helper()
	l, err := AcquireLease(f.req.Root, nonce)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := l.LockHandles(handles...); err != nil {
		f.t.Fatal(err)
	}
	return l
}

func (f *retainedFleet) acknowledge(l *Lease, v *tmuxSeatView, holder HolderIdentity) *Lease {
	f.t.Helper()
	ticket, err := LoadExecutionTicket(f.req.Root, v.handle)
	if err != nil {
		f.t.Fatal(err)
	}
	if ticket.Provider == CodexProvider {
		recoverExited, attempt := ticket.RecoverExitedSeat, ticket.RecoveryAttempt
		ticket.RecoverExitedSeat, ticket.RecoveryAttempt = false, nil
		if err := writeExecutionTicket(f.req.Root, l, ticket, false); err != nil {
			f.t.Fatal(err)
		}
		if err := l.Release(); err != nil {
			f.t.Fatal(err)
		}
		env := make([]string, 0, len(ticket.TargetEnv))
		for key, value := range ticket.TargetEnv {
			env = append(env, key+"="+value)
		}
		// Production supplies the AMQ identity in the execution environment,
		// not in the committed TargetEnv the Codex adapter admits (point 9).
		env = append(env, executionTestIdentity(ticket.SessionRoot, f.req.ProjectRoot, ticket.Handle)...)
		if _, err := PrepareExecution(f.req.Root, ticket.Handle, ticket.LaunchNonce, ExecutionEnvelope{
			Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable, ProviderExecutable: ticket.ProviderExecutable,
			TargetArgv: ticket.TargetArgv, Environment: env, Execution: ticket.Execution,
		}); err != nil {
			f.t.Fatal(err)
		}
		l = f.lock(ticket.LaunchNonce, f.handles)
		ticket, err = LoadExecutionTicket(f.req.Root, ticket.Handle)
		if err != nil {
			f.t.Fatal(err)
		}
		ticket.RecoverExitedSeat, ticket.RecoveryAttempt = recoverExited, attempt
		ticket.ProviderProcess = &holder
	} else {
		// Other providers use final acknowledgement; Codex keeps its real spawn state.
		ticket.State, ticket.Reason = ExecutionAcknowledged, "child_spawn_acknowledged"
	}
	if ticket.PreSpawnAcquire {
		ticket.EvidenceRefs = []string{"sha256:" + strings.Repeat("a", 64)}
		for _, agent := range f.agents {
			if agent.plan.Handle == ticket.Handle {
				ticket.ConversationID = agent.plan.ConversationID
			}
		}
	}
	ticket.TmuxPane = &TmuxSeatProcess{Session: v.session, Window: v.window, Pane: v.pane, LayoutNonce: v.layout, Server: f.holder, PaneProcess: f.holder, Exec: holder}
	if !v.dead {
		ticket.TmuxPane.PaneProcess = holder
	}
	if err := writeExecutionTicket(f.req.Root, l, ticket, false); err != nil {
		f.t.Fatal(err)
	}
	return l
}

// The fake server exposes the same two observations as tmux. After dispatch,
// the replacement publishes its ticket under the same lease as a real wrapper.
func (f *retainedFleet) run(_ context.Context, args ...string) (string, error) {
	if slices.Equal(args, []string{"-V"}) {
		return "tmux 3.4", nil
	}
	args = args[2:] // private -L test socket
	switch args[0] {
	case "has-session":
		return "", nil
	case "show-environment":
		return tmuxNonceEnvironment + "=" + testLaunchNonce, nil
	case "capture-pane":
		return "", nil
	case "list-panes":
		var rows []string
		if strings.Contains(args[len(args)-1], "pane_dead_status") {
			for _, pane := range f.panes {
				dead := map[bool]string{false: "0", true: "1"}[pane.dead]
				rows = append(rows, strings.Join([]string{strconv.Itoa(pane.serverPID), pane.epoch, pane.pane, dead, "", ""}, tmuxFieldSeparator))
			}
			return strings.Join(rows, "\n"), nil
		}
		if f.fault == "unknown layout" {
			rows = append(rows, "$1|trial|%9|unbound")
		}
		for _, pane := range f.panes {
			rows = append(rows, "$1|trial|"+pane.pane+"|"+pane.handle)
		}
		return strings.Join(rows, "\n"), nil
	}
	if slices.Equal(args, []string{"display-message", "-p", "#{pid}"}) {
		return strconv.Itoa(f.holder.PID), nil
	}
	v := f.panes[args[3]]
	switch args[0] {
	case "display-message":
		if v == nil || (v.pane == "%0" && f.fault == "missing pane") {
			return "", errors.New("pane missing")
		}
		if f.spawning == v.pane {
			ticket, err := LoadExecutionTicket(f.req.Root, v.handle)
			if err != nil {
				f.t.Fatal(err)
			}
			lease := f.lock(ticket.LaunchNonce, []string{v.handle})
			v.generation, v.dead, v.deadTime = ticket.LaunchNonce, false, ""
			v.panePID = f.holder.PID
			lease = f.acknowledge(lease, v, f.holder)
			if err := lease.Release(); err != nil {
				f.t.Fatal(err)
			}
			f.spawning = ""
		}
		dead := "0"
		if v.dead {
			dead = "1"
		}
		if args[4] == tmuxFormat("pane_id", "pane_dead", tmuxSeatGenerationOption) {
			return v.pane + "|" + dead + "|" + v.generation, nil
		}
		return fmt.Sprintf("%s|%s|%s|%s|%s|%s|%d|%d|%s|%s|on|%s|1", v.session, v.window, v.pane, v.handle, v.layout, v.generation, v.serverPID, v.panePID, dead, v.deadTime, v.epoch), nil
	case "if-shell":
		if v == nil || !v.dead || !strings.Contains(args[4], "#{pane_dead}") || !strings.Contains(args[5], " ; respawn-pane -t "+v.pane+" ") || strings.Contains(args[5], "respawn-pane -k") {
			f.t.Fatalf("unguarded dispatch: %v", args)
		}
		f.dispatches = append(f.dispatches, v.pane)
		if f.fault == "refused dispatch" && v.pane == "%1" {
			return "", errors.New("raw tmux command")
		}
		if f.fault == "consumed without replacement" {
			ticket, err := LoadExecutionTicket(f.req.Root, v.handle)
			if err != nil {
				f.t.Fatal(err)
			}
			v.generation = ticket.LaunchNonce
			return "", errors.New("respawn interrupted after consuming the generation")
		}
		if f.fault == "before dispatch" {
			return "", errors.New("dispatch interrupted")
		}
		f.spawning = v.pane
		if f.fault == "after dispatch" {
			return "", errors.New("acknowledgment lost")
		}
		return "dispatched", nil
	default:
		f.t.Fatalf("unexpected tmux command: %v", args)
		return "", nil
	}
}

func TestRecoveryRefusesUnprovenProviderBeforeRespawn(t *testing.T) {
	for _, provider := range []string{GrokProvider, AgyProvider, CursorProvider} {
		t.Run(provider, func(t *testing.T) {
			f := newRetainedFleet(t, []string{"first"}, "", provider)
			before, err := LoadExecutionTicket(f.req.Root, "first")
			if err != nil {
				t.Fatal(err)
			}
			_, _, _, proceed, err := chooseReconcileBackend(&f.req, f.lease, f.agents, f.binding, true, false, true, &f.result, new(bool))
			if proceed || err != nil {
				t.Fatalf("proceed %v, error %v", proceed, err)
			}
			if len(f.dispatches) != 0 {
				t.Fatalf("unproven %s respawned panes %v", provider, f.dispatches)
			}
			wantRemedy := "amq launch seat replace --session " + f.req.Session + " --handle first"
			if !strings.Contains(f.result.Reason, "runtime conversation evidence unavailable for "+provider) || !strings.Contains(f.result.Remedy, wantRemedy) {
				t.Fatalf("refusal = %+v, want %q", f.result, wantRemedy)
			}
			ticket, err := LoadExecutionTicket(f.req.Root, "first")
			if err != nil || ticket.RecoveryAttempt != nil || !reflect.DeepEqual(ticket, before) {
				t.Fatalf("refusal changed the execution ticket: before=%+v after=%+v, %v", before, ticket, err)
			}
		})
	}
}

// Review finding: The managed Codex recovery design requires proof before an attempt ticket or tmux respawn can mutate the seat.
func TestRecoveryCodexProofRunsBeforeRespawn(t *testing.T) {
	f := newRetainedFleet(t, []string{"first"}, "", CodexProvider)
	called := false
	f.req.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		if state == SeatExited {
			called = true
			return "", errors.Join(ErrResumeProofUnavailable, errors.New("proof refused"))
		}
		return "wake/" + ticket.LaunchNonce, nil
	}
	before, err := LoadExecutionTicket(f.req.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, proceed, err := chooseReconcileBackend(&f.req, f.lease, f.agents, f.binding, true, false, true, &f.result, new(bool))
	if proceed || err != nil || !called {
		t.Fatalf("proceed=%v called=%t error=%v", proceed, called, err)
	}
	if len(f.dispatches) != 0 {
		t.Fatalf("proof failure respawned panes %v", f.dispatches)
	}
	if want := seatReplaceRecoveryRemedy(f.req.Session, "first"); f.result.Remedy != want {
		t.Fatalf("proof refusal remedy = %q, want %q", f.result.Remedy, want)
	}
	after, err := LoadExecutionTicket(f.req.Root, "first")
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("proof failure changed the ticket: %v", err)
	}
}

// Review finding: The managed Codex recovery design keeps a plain operational refusal on its existing remedy instead of offering fresh replacement.
func TestRecoveryCodexOperationalErrorKeepsRemedy(t *testing.T) {
	f := newRetainedFleet(t, []string{"first"}, "", CodexProvider)
	called := false
	f.req.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		if state == SeatExited {
			called = true
			return "", errors.New("previous wake is alive")
		}
		return "wake/" + ticket.LaunchNonce, nil
	}
	_, _, _, proceed, err := chooseReconcileBackend(&f.req, f.lease, f.agents, f.binding, true, false, true, &f.result, new(bool))
	if proceed || err != nil || !called || f.result.Remedy != "" || len(f.dispatches) != 0 {
		t.Fatalf("operational refusal = %+v proceed=%t dispatches=%v error=%v", f.result, proceed, f.dispatches, err)
	}
}

// Review finding: Real embedded Codex execution stays spawn_attempted; tmux must close and confirm recovery without a synthetic acknowledgement.
func TestCodexRecoverySucceedsWithPrepareExecutionState(t *testing.T) {
	f := newRetainedFleet(t, []string{"first"}, "", CodexProvider)
	_, _, _, proceed, err := chooseReconcileBackend(&f.req, f.lease, f.agents, f.binding, true, false, true, &f.result, new(bool))
	if proceed || err != nil || f.result.Outcome != OutcomeRecovered || len(f.dispatches) != 1 {
		t.Fatalf("recovery = %+v proceed=%t dispatches=%v error=%v", f.result, proceed, f.dispatches, err)
	}
	ticket, err := LoadExecutionTicket(f.req.Root, "first")
	if err != nil || !realCodexSpawnExecution(ticket) {
		t.Fatalf("real Codex replacement was not confirmed: state=%s ready=%t error=%v", ticket.State, realCodexSpawnExecution(ticket), err)
	}
	if ticket.ProviderProcess == nil || !reflect.DeepEqual(ticket.TargetArgv, f.agents[0].plan.Argv) ||
		!reflect.DeepEqual(ticket.DynamicArgv, f.agents[0].plan.DynamicArgv) || len(ticket.TargetEnv) != 0 {
		t.Fatalf("persisted replacement handoff = argv %v dynamic %+v env %#v attempt=%+v process=%+v, plan argv %v dynamic %+v env %#v",
			ticket.TargetArgv, ticket.DynamicArgv, ticket.TargetEnv, ticket.RecoveryAttempt, ticket.ProviderProcess,
			f.agents[0].plan.Argv, f.agents[0].plan.DynamicArgv, f.agents[0].plan.EnvOverlay)
	}
}

// A launch that stopped after writing the
// attempt ticket but before dispatch leaves the dead Codex seat with a
// pending ordinary RecoveryAttempt and no provider process. Recovery must
// dispatch the retry, not refuse forever on the missing live image.
func TestCodexRecoveryDispatchesUnexecutedAttempt(t *testing.T) {
	f := newRetainedFleet(t, []string{"first"}, "", CodexProvider)
	first := f.agents[0].plan.Handle
	pending, err := LoadExecutionTicket(f.req.Root, first)
	if err != nil {
		t.Fatal(err)
	}
	// The launch died before respawn: the ordinary attempt survives, no
	// provider ran, and the pane is gone. Match the ticket nonce to the lease.
	pending.RecoveryAttempt = &TmuxSeatAttempt{PreviousGeneration: testLaunchNonce, Previous: *pending.TmuxPane,
		ExitedAt: "123", Authority: f.result.SemanticDigest, Neighbors: map[string]string{}}
	pending.LaunchNonce = f.lease.LaunchNonce()
	pending.TmuxPane = nil
	pending.State = ExecutionPending
	pending.ProviderProcess = nil
	if err := writeExecutionTicket(f.req.Root, f.lease, pending, false); err != nil {
		t.Fatal(err)
	}
	_, _, _, proceed, err := chooseReconcileBackend(&f.req, f.lease, f.agents, f.binding, true, false, true, &f.result, new(bool))
	if proceed || err != nil || f.result.Outcome != OutcomeRecovered || len(f.dispatches) == 0 {
		t.Fatalf("unexecuted-attempt recovery = %+v proceed=%t dispatches=%v error=%v, want a dispatch", f.result, proceed, f.dispatches, err)
	}
}

// The planned replacement executable is checked before the attempt tickets are
// written. A Node-launched planned program must refuse with
// ErrResumeProofUnavailable and dispatch nothing; a nil hook allows the
// dispatch. The launch layer never checks the provider name.
func TestRecoverSeatChecksPlannedExecutableBeforeDispatch(t *testing.T) {
	f := newRetainedFleet(t, []string{"first"}, "", CodexProvider)
	var gotProvider, gotHandle string
	var gotArgv []string
	f.req.CheckReplacementExecutable = func(provider, handle string, plannedArgv []string) error {
		gotProvider, gotHandle, gotArgv = provider, handle, plannedArgv
		return errors.New("planned program is a Node launcher")
	}
	_, _, _, proceed, err := chooseReconcileBackend(&f.req, f.lease, f.agents, f.binding, true, false, true, &f.result, new(bool))
	if proceed || err != nil || len(f.dispatches) != 0 {
		t.Fatalf("node planned program dispatched: result=%+v proceed=%t dispatches=%v error=%v", f.result, proceed, f.dispatches, err)
	}
	if !strings.Contains(f.result.Reason, "planned program is a Node launcher") {
		t.Fatalf("refusal reason = %q, want the typed Node-launcher refusal", f.result.Reason)
	}
	if gotProvider != CodexProvider || gotHandle != "first" || len(gotArgv) == 0 {
		t.Fatalf("hook received provider=%q handle=%q argv=%v, want the Codex plan", gotProvider, gotHandle, gotArgv)
	}
	// The Node refusal is a resume-proof failure, so the seat-replace remedy is
	// attached and the dead seat's ticket is left unchanged (no dispatch).
	if want := seatReplaceRecoveryRemedy(f.req.Session, "first"); f.result.Remedy != want {
		t.Fatalf("remedy = %q, want %q", f.result.Remedy, want)
	}
	ticket, err := LoadExecutionTicket(f.req.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	if ticket.RecoveryAttempt != nil {
		t.Fatalf("refusal wrote a recovery attempt: %+v", ticket.RecoveryAttempt)
	}
}

// Review finding: The managed Codex recovery design requires post-dispatch proof failures to preserve the attempt evidence and inspection remedy.
func TestCodexReplacementProofFailureRetainsAttempt(t *testing.T) {
	f := newRetainedFleet(t, []string{"first"}, "", CodexProvider)
	var cancel context.CancelFunc
	f.req.Context, cancel = context.WithTimeout(f.req.Context, 500*time.Millisecond)
	defer cancel()
	f.req.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		switch state {
		case SeatExited:
			return "", nil
		case SeatReplacement:
			if ticket.RecoveryAttempt == nil {
				t.Fatal("replacement ticket lost its attempt binding")
			}
			return "", errors.New("writer lock released during confirmation")
		default:
			return "wake/" + ticket.LaunchNonce, nil
		}
	}
	if err := f.lease.Release(); err != nil {
		t.Fatal(err)
	}
	got, err := Reconcile(f.req)
	if err != nil || len(f.dispatches) != 1 {
		t.Fatalf("dispatches=%v error=%v", f.dispatches, err)
	}
	wantRemedy := unconfirmedSeatRemedy(f.binding, f.req.Session)
	if got.Outcome != OutcomeActionRequired || !strings.Contains(got.Reason, wantRemedy) {
		t.Fatalf("replacement failure result = %+v, want remedy %q", got, wantRemedy)
	}
	ticket, err := LoadExecutionTicket(f.req.Root, "first")
	if err != nil || ticket.RecoveryAttempt == nil || ticket.RecoveryAttempt.PreviousGeneration != f.binding.LaunchNonce || ticket.LaunchNonce == f.binding.LaunchNonce {
		t.Fatalf("replacement attempt was not retained: %+v, %v", ticket.RecoveryAttempt, err)
	}
}

// Review finding: The managed Codex recovery design admits embedded capture but keeps daemon and wrapped execution refused.
func TestResumeProofSupportedCodexShapes(t *testing.T) {
	freshFixture := newFirstGenerationCodexRexFixture(t)
	fresh, err := LoadExecutionTicket(freshFixture.request.Root, "codex-worker")
	if err != nil {
		t.Fatal(err)
	}
	resumedFixture := newRetainedFleet(t, []string{"first"}, "", CodexProvider)
	resumed, err := LoadExecutionTicket(resumedFixture.req.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	// Shape checks run on tmux, the only backend that supports Codex resume
	// proof. The Rex fixture verifies the backend refusal.
	daemon := resumed
	daemon.PreSpawnAcquire = true
	wrapped := resumed
	wrapped.Wrapper = &Wrapper{}
	wrongHolder := resumed
	other := *resumed.ProviderProcess
	other.PID++
	wrongHolder.ProviderProcess = &other
	// A launch that stopped after writing the attempt ticket but
	// before respawn leaves a pending ticket with no provider process. An
	// ordinary RecoveryAttempt is itself the evidence (written only after the
	// previous execution passed the proof), so the retry resumes; a
	// FreshReplace attempt carries no such proof and still refuses.
	unexecuted := resumed
	unexecuted.State = ExecutionPending
	unexecuted.ProviderProcess = nil
	unexecuted.RecoveryAttempt = &TmuxSeatAttempt{}
	freshReplace := unexecuted
	freshReplace.RecoveryAttempt = &TmuxSeatAttempt{FreshReplace: true}
	nonCodexAttempt := unexecuted
	nonCodexAttempt.Provider = AgyProvider
	for _, tc := range []struct {
		name   string
		ticket ExecutionTicket
		want   bool
	}{
		{"embedded resumed", resumed, true},
		{"rex backend", fresh, false},
		{"daemon", daemon, false},
		{"wrapped", wrapped, false},
		{"different provider process", wrongHolder, false},
		{"unexecuted ordinary attempt resumes", unexecuted, true},
		{"unexecuted fresh-replace attempt refuses", freshReplace, false},
		{"unexecuted non-Codex attempt refuses", nonCodexAttempt, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResumeProofSupported(tc.ticket); got != tc.want {
				t.Fatalf("ResumeProofSupported = %t, want %t", got, tc.want)
			}
		})
	}
}

// A fresh Codex ticket has no conversation ID even after its notify hook makes
// the conversation ready. Recovery must report the record's ID, not the ticket.
func TestRecoverSeatFreshCodexReportsRecordedConversation(t *testing.T) {
	f := newRetainedFleet(t, []string{"first"}, "", CodexProvider)
	_, executable := testExecutable(t, CodexProvider)
	fresh, err := NewCodexAdapter(executable).PlanFresh(PlanRequest{Handle: "first",
		AMQExecutable: f.req.AMQPath, SessionRoot: f.req.Root.Base(), ProjectRoot: f.req.ProjectRoot, Cwd: f.req.ProjectRoot,
		LaunchNonce: testLaunchNonce, ResumePolicy: ResumeEnabled})
	if err != nil {
		t.Fatal(err)
	}
	// Keep the original ticket/record generation, but make its argv exactly the
	// fresh Codex plan. A fresh ticket normally has no conversation ID.
	ticket, err := LoadExecutionTicket(f.req.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	ticket.ProviderExecutable = executable
	ticket.TargetArgv = fresh.Argv
	ticket.DynamicArgv = fresh.DynamicArgv
	ticket.ConversationID = ""
	if err := f.lease.Release(); err != nil {
		t.Fatal(err)
	}
	oldLease := f.lock(testLaunchNonce, f.handles)
	if err := writeExecutionTicket(f.req.Root, oldLease, ticket, true); err != nil {
		t.Fatal(err)
	}
	if err := oldLease.Release(); err != nil {
		t.Fatal(err)
	}
	f.lease = f.lock(testConversationID, f.handles)
	f.agents[0].plan, err = NewCodexAdapter(executable).PlanResume(ResumeRequest{PlanRequest: PlanRequest{Handle: "first",
		AMQExecutable: f.req.AMQPath, SessionRoot: f.req.Root.Base(), ProjectRoot: f.req.ProjectRoot, Cwd: f.req.ProjectRoot,
		LaunchNonce: f.lease.LaunchNonce(), ResumePolicy: ResumeEnabled}, Conversation: f.agents[0].record.Identity})
	if err != nil {
		t.Fatal(err)
	}
	f.panes["%0"].dead, f.panes["%0"].deadTime = true, "123"
	_, _, _, proceed, err := chooseReconcileBackend(&f.req, f.lease, f.agents, f.binding, true, false, true, &f.result, new(bool))
	if err != nil || proceed || f.result.Outcome != OutcomeRecovered {
		t.Fatalf("fresh Codex recovery = proceed %t, error %v, result %+v", proceed, err, f.result)
	}
	if got, want := f.result.Agents[0].ResumedID, f.agents[0].record.Identity.ID; got != want {
		t.Fatalf("fresh Codex resumed ID = %q, want recorded %q", got, want)
	}
}

func TestRecoveryAnotherCodexHomeNamesHomeWithoutSeatReplace(t *testing.T) {
	f := newRetainedFleet(t, []string{"first"}, "", CodexProvider)
	f.agents[0].plan.ConversationID = f.agents[0].record.Identity.ID
	f.result.Agents[0].ConversationDisposition = DispositionResumed
	f.req.CheckSeatRuntime = func(ticket ExecutionTicket, _ SeatRuntimeState) (string, error) {
		return "", fmt.Errorf("resume proof unavailable for %s: %w", ticket.Provider,
			errors.Join(ErrResumeProofUnavailable, &harnessidentity.CodexHomeMismatchError{
				Thread: testConversationID, RecordedHome: "/recorded/home", RequestedHome: "/requested/home",
			}))
	}
	f.panes["%0"].dead, f.panes["%0"].deadTime = true, "123"
	_, _, _, proceed, err := chooseReconcileBackend(&f.req, f.lease, f.agents, f.binding, true, false, true, &f.result, new(bool))
	if err != nil || proceed {
		t.Fatalf("another-home recovery = proceed %t, error %v", proceed, err)
	}
	if !strings.Contains(f.result.Reason, "run amq launch with CODEX_HOME=/recorded/home") ||
		strings.Contains(f.result.Reason, "seat replace") || strings.Contains(f.result.Remedy, "seat replace") {
		t.Fatalf("another-home reason = %q, remedy = %q", f.result.Reason, f.result.Remedy)
	}
}

func TestRecoveryDeadUnprovenNeighborDoesNotBlockPi(t *testing.T) {
	f := newRetainedFleet(t, []string{"first", "second"}, "", GrokProvider)
	f.req.Config.Agents[0], f.req.Config.Agents[1] = f.req.Config.Agents[1], f.req.Config.Agents[0]
	before, err := LoadExecutionTicket(f.req.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, proceed, err := chooseReconcileBackend(&f.req, f.lease, f.agents, f.binding, true, false, true, &f.result, new(bool))
	if proceed || err != nil {
		t.Fatalf("proceed %v, error %v", proceed, err)
	}
	if !slices.Equal(f.dispatches, []string{"%1"}) {
		t.Fatalf("dispatches = %v, want only the Pi replacement", f.dispatches)
	}
	second := f.result.Agents[1]
	if second.Handle != "second" || second.RecoveredPane != "%1" || second.ConversationDisposition != DispositionResumed {
		t.Fatalf("Pi seat was not recovered: %+v", second)
	}
	if !strings.Contains(f.result.Remedy, "amq launch seat replace --session collab --handle first") {
		t.Fatalf("unproven neighbor remedy = %q", f.result.Remedy)
	}
	after, err := LoadExecutionTicket(f.req.Root, "first")
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("unproven neighbor ticket changed: before=%+v after=%+v, %v", before, after, err)
	}
}

func TestRecoveryNoTurnSeatNamesSeatReplace(t *testing.T) {
	f := newRetainedFleet(t, []string{"second"}, "")
	f.agents = f.agents[1:]
	f.result.Agents[0].ConversationDisposition = DispositionFreshAfterStale
	f.result.Agents[0].Reason = ReasonStaleConversation
	_, _, _, proceed, err := chooseReconcileBackend(&f.req, f.lease, f.agents, f.binding, true, false, true, &f.result, new(bool))
	if proceed || err != nil {
		t.Fatalf("proceed %v, error %v", proceed, err)
	}
	if len(f.dispatches) != 0 {
		t.Fatalf("no-turn fleet dispatched %v", f.dispatches)
	}
	if f.result.Remedy != "amq launch seat replace --session collab --handle first" {
		t.Fatalf("no-turn remedy = %q", f.result.Remedy)
	}
}

func TestUnprovenOutstandingAttemptDoesNotOfferSeatReplace(t *testing.T) {
	f := newRetainedFleet(t, []string{"first"}, "", GrokProvider)
	ticket, err := LoadExecutionTicket(f.req.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	ticket.RecoveryAttempt = &TmuxSeatAttempt{PreviousGeneration: testLaunchNonce, Previous: *ticket.TmuxPane,
		ExitedAt: "123", Authority: f.result.SemanticDigest, Neighbors: map[string]string{}}
	ticket.LaunchNonce = f.lease.LaunchNonce()
	ticket.TmuxPane = nil
	ticket.State = ExecutionPending
	if err := writeExecutionTicket(f.req.Root, f.lease, ticket, false); err != nil {
		t.Fatal(err)
	}
	_, _, _, proceed, err := chooseReconcileBackend(&f.req, f.lease, f.agents, f.binding, true, false, true, &f.result, new(bool))
	if proceed || err != nil {
		t.Fatalf("proceed %v, error %v", proceed, err)
	}
	if strings.Contains(f.result.Remedy, "seat replace") || strings.Contains(f.result.Reason, "seat replace") ||
		!strings.Contains(f.result.Reason, "runtime conversation evidence unavailable for grok") || !strings.Contains(f.result.Reason, "retry amq launch --session collab") {
		t.Fatalf("outstanding attempt remedy = %q, reason = %q", f.result.Remedy, f.result.Reason)
	}
}

// Finding agent-message-queue-ty7i: with recover_exited_seats on, the launch
// refused a seat without a saved conversation and named no command.
func TestRecoveryWithoutSavedConversationNamesReplacement(t *testing.T) {
	f := newRetainedFleet(t, []string{"first"}, "")
	f.agents[0].write = true
	if err := WriteConversation(f.req.Root, f.lease, ConversationRecord{Version: ConversationVersion, Handle: "first", State: CapturePending, LaunchNonce: testLaunchNonce}); err != nil {
		t.Fatal(err)
	}
	for _, pane := range f.panes {
		pane.epoch = "456"
	}
	f.binding.Resources.Resources = append(f.binding.Resources.Resources, ResourceIdentity{OpaqueID: tmuxStartPrefix + "456"})
	_, _, _, proceed, err := chooseReconcileBackend(&f.req, f.lease, f.agents, f.binding, true, false, false, &f.result, new(bool))
	if proceed || err != nil {
		t.Fatalf("proceed %v, error %v", proceed, err)
	}
	if !strings.Contains(f.result.Reason, "missing bound pane or saved conversation") || !strings.Contains(f.result.Detail, "seat first: the program in pane %0 ended") ||
		!strings.HasSuffix(f.result.Remedy, "first has no saved conversation and starts a new one; then run amq launch seat replace --session collab --handle first") {
		t.Fatalf("reason %q, detail %q, remedy %q", f.result.Reason, f.result.Detail, f.result.Remedy)
	}
}

func TestUnprovenLiveOutstandingAttemptDoesNotOfferSeatReplace(t *testing.T) {
	f := newRetainedFleet(t, []string{"first"}, "", GrokProvider)
	ticket, err := LoadExecutionTicket(f.req.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	ticket.RecoveryAttempt = &TmuxSeatAttempt{PreviousGeneration: testLaunchNonce, Previous: *ticket.TmuxPane,
		ExitedAt: "123", Authority: f.result.SemanticDigest, Neighbors: map[string]string{}}
	ticket.LaunchNonce = f.lease.LaunchNonce()
	ticket.TmuxPane.Exec = f.holder
	ticket.TmuxPane.PaneProcess = f.holder
	if err := writeExecutionTicket(f.req.Root, f.lease, ticket, false); err != nil {
		t.Fatal(err)
	}
	f.panes["%0"].dead = false
	f.panes["%0"].deadTime = ""
	f.panes["%0"].generation = ticket.LaunchNonce
	_, _, _, proceed, err := chooseReconcileBackend(&f.req, f.lease, f.agents, f.binding, true, false, true, &f.result, new(bool))
	if proceed || err != nil {
		t.Fatalf("proceed %v, error %v", proceed, err)
	}
	if strings.Contains(f.result.Remedy, "seat replace") || strings.Contains(f.result.Reason, "start fresh with amq launch seat replace") ||
		!strings.Contains(f.result.Reason, "runtime conversation evidence unavailable for grok") || !strings.Contains(f.result.Reason, "retry amq launch --session collab") {
		t.Fatalf("live outstanding attempt remedy = %q, reason = %q", f.result.Remedy, f.result.Reason)
	}
}

// Review found that a keep-and-join intent mixed a legacy hostname with
// the machine identity in the journal, preventing the new seat from joining.
func TestTmuxJoinFreezesMigratedBinding(t *testing.T) {
	old := currentMachineIdentity
	t.Cleanup(func() { currentMachineIdentity = old })
	currentMachineIdentity = func() string { return "" }
	f := newRetainedFleet(t, nil, "")
	currentMachineIdentity = func() string { return "machine:019c5a10-75d8-7eef-8db7-4057000000a1" }
	session, err := tmuxSessionName(f.req.ProjectRoot, f.req.Session)
	if err != nil {
		t.Fatal(err)
	}
	f.binding.Resources.Resources[0].OpaqueID = tmuxSessionResource("$1", session)
	if err := WriteBinding(f.req.Root, f.lease, f.binding); err != nil {
		t.Fatal(err)
	}
	f.backend.run = func(ctx context.Context, args ...string) (string, error) {
		out, err := f.run(ctx, args...)
		return strings.ReplaceAll(out, "|trial|", "|"+session+"|"), err
	}
	if err := f.lease.Release(); err != nil {
		t.Fatal(err)
	}
	f.req.OnLive = map[string]string{"first": OnLiveKeep, "second": OnLiveKeep, "observer": OnLiveKeep, "extra": OnLiveKeep}
	f.req.Config.Agents = append(f.req.Config.Agents, ProjectAgentConfig{Handle: "extra", Adapter: PiProvider, Command: []string{PiProvider}, ResumePolicy: ResumeFresh})
	stop := errors.New("stop before tmux dispatch")
	f.req.CrashHook = func(stage string) error {
		if stage == "journal_written" {
			return stop
		}
		return nil
	}
	got, err := Reconcile(f.req)
	if !errors.Is(err, stop) {
		t.Fatalf("join did not reach journal: %v %s %s", err, got.Outcome, got.Reason)
	}
	journal, err := LoadJournal(f.req.Root)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := LoadBinding(f.req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if journal.HostIdentity != currentMachineIdentity() || binding.HostIdentity != journal.HostIdentity || !reflect.DeepEqual(journal.JoinBinding, &binding) {
		t.Fatal("join did not freeze the persisted machine binding")
	}
}
