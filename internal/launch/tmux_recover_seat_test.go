//go:build darwin || linux

package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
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
			_, _, _, proceed, err := chooseReconcileBackend(f.req, f.lease, f.agents, f.binding, true, true, &f.result)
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
			for _, row := range f.result.Agents {
				if slices.Contains(tc.dead, row.Handle) && (row.RecoveredPane == "" || row.ResumedID == "") {
					t.Fatalf("missing recovery: %+v", row)
				}
			}
		})
	}
}

type retainedFleet struct {
	t               *testing.T
	req             ReconcileRequest
	binding         BindingRecord
	agents          []plannedAgent
	backend         *TmuxBackend
	result          ReconcileResult
	lease           *Lease
	holder          HolderIdentity
	panes           map[string]*tmuxSeatView
	dispatches      []string
	fault, spawning string
	focused         bool
}

func newRetainedFleet(t *testing.T, dead []string, fault string) *retainedFleet {
	t.Helper()
	req := reconcileFixture(t, &reconcileBackend{name: LauncherTMux})
	holder, err := HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	f := &retainedFleet{t: t, req: req, holder: holder, panes: make(map[string]*tmuxSeatView), fault: fault, backend: NewTmuxBackend("tmux")}
	f.backend.run = f.run
	f.backend.socketName = "test"
	f.req.Context = context.Background()
	f.req.Config.RecoverExitedSeats = true
	f.req.Config.Agents = nil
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
	initial := f.lock(testLaunchNonce, handles)
	for i, h := range handles {
		provider, mode := PiProvider, AdapterModeMint
		if h == "observer" {
			provider, mode = CursorProvider, AdapterModeCapture
		}
		pane := fmt.Sprintf("%%%d", i)
		f.binding.Resources.Resources = append(f.binding.Resources.Resources, ResourceIdentity{OpaqueID: tmuxPaneResource(pane), Agent: h})
		f.req.Config.Agents = append(f.req.Config.Agents, ProjectAgentConfig{Handle: h, Adapter: provider, ResumePolicy: ResumeEnabled})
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
		a := plannedAgent{index: i, record: record, adapter: reconcileAdapter{name: provider, mode: mode, available: true},
			plan: AgentPlan{Handle: h, Cwd: req.ProjectRoot, Argv: []string{f.req.AMQPath}, LaunchNonce: testLaunchNonce,
				AdapterMode: mode, ConversationID: id},
		}
		f.agents = append(f.agents, a)
		f.result.Agents = append(f.result.Agents, AgentReconcileResult{Handle: h, ConversationDisposition: DispositionResumed})
		if err := writeTicketsForAttempt(f.req, initial, []plannedAgent{a}, f.req.AMQPath, LauncherTMux, f.binding.Profile, nil); err != nil {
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
		f.acknowledge(initial, v, exec)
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

func (f *retainedFleet) acknowledge(l *Lease, v *tmuxSeatView, holder HolderIdentity) {
	f.t.Helper()
	ticket, err := LoadExecutionTicket(f.req.Root, v.handle)
	if err != nil {
		f.t.Fatal(err)
	}
	ticket.State, ticket.Reason = ExecutionAcknowledged, "child_spawn_acknowledged"
	ticket.TmuxPane = &TmuxSeatProcess{Session: v.session, Window: v.window, Pane: v.pane, LayoutNonce: v.layout, Server: f.holder, PaneProcess: f.holder, Exec: holder}
	if err := writeExecutionTicket(f.req.Root, l, ticket, false); err != nil {
		f.t.Fatal(err)
	}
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
	case "list-panes":
		var rows []string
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
			f.acknowledge(lease, v, f.holder)
			if err := lease.Release(); err != nil {
				f.t.Fatal(err)
			}
			f.spawning = ""
		}
		dead := "0"
		if v.dead {
			dead = "1"
		}
		if args[4] == tmuxFormat("pane_id", "pane_dead") {
			return v.pane + "|" + dead, nil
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
		f.spawning = v.pane
		return "dispatched", nil
	default:
		f.t.Fatalf("unexpected tmux command: %v", args)
		return "", nil
	}
}
