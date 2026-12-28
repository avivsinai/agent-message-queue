package launch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// k58q: only this run's matching ticket may settle a newly opened seat.
func TestAcceptExecAcknowledgementRejectsAnotherHolder(t *testing.T) {
	holder := HolderIdentity{PID: 42, ProcessStart: "start", BootID: "boot"}
	acknowledged := ExecutionTicket{ExecutionProcess: &holder, LauncherExecutableIdentity: "launcher"}
	other := holder
	other.ProcessStart = "another holder"
	if _, ok := acceptExecAcknowledgement(ExecutionTicket{}, acknowledged, other); ok {
		t.Fatal("accepted an acknowledgement from another process incarnation")
	}
	// Review finding: embedded Codex proves its provider through the holder,
	// not a wrapper's ExecutionProcess, so that provider holder must match too.
	embedded := ExecutionTicket{Provider: CodexProvider, Mode: AdapterModeCapture, Backend: LauncherTMux,
		LaunchNonce: "nonce", State: ExecutionSpawnAttempted, ProviderProcess: &holder}
	if _, ok := acceptExecAcknowledgement(ExecutionTicket{}, embedded, other); ok {
		t.Fatal("accepted embedded Codex from another provider holder")
	}
	if ticket, ok := acceptExecAcknowledgement(ExecutionTicket{}, embedded, holder); !ok {
		t.Fatalf("rejected embedded Codex with its matching provider holder: %+v", ticket)
	}
	if ticket, ok := acceptExecAcknowledgement(ExecutionTicket{}, acknowledged, holder); !ok || ticket.ExecutionProcess == nil || ticket.LauncherExecutableIdentity != "launcher" {
		t.Fatalf("rejected the acknowledging holder: %+v, %t", ticket, ok)
	}
}

func TestProviderExecConfirmed(t *testing.T) {
	dir := t.TempDir()
	launcher := filepath.Join(dir, "amq")
	provider := filepath.Join(dir, "claude")
	for path, body := range map[string]string{launcher: "launcher", provider: "provider"} {
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	launcherID, err := probeExecutableIdentityJSON(launcher)
	if err != nil {
		t.Fatal(err)
	}
	_, amqID, err := canonicalFile(launcher)
	if err != nil {
		t.Fatal(err)
	}
	_, providerID, err := canonicalFile(provider)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	oldInspect, oldExecutable := inspectProcess, readProcessExecutable
	t.Cleanup(func() { inspectProcess, readProcessExecutable = oldInspect, oldExecutable })
	inspectProcess = func(pid int) processInfo {
		return processInfo{PID: pid, Running: true, StartToken: holder.ProcessStart, BootID: holder.BootID}
	}
	path := launcher
	readProcessExecutable = func(int) (string, error) { return path, nil }
	ticket := ExecutionTicket{ExecutionProcess: &holder, LauncherExecutableIdentity: launcherID, ProviderExecutableIdentity: providerID, AMQExecutable: launcher, AMQExecutableIdentity: amqID}
	if providerExecConfirmed(ticket) {
		t.Fatal("still running the launcher image was accepted as provider execution")
	}
	// A different AMQ image is still the launcher, even if the older binary's
	// file identity differs from this run's recorded identity.
	path = filepath.Join(dir, "older-amq")
	if err := os.WriteFile(path, []byte("older launcher"), 0o700); err != nil {
		t.Fatal(err)
	}
	ticket.AMQExecutable = path
	if providerExecConfirmed(ticket) {
		t.Fatal("the canonical AMQ launcher path was accepted after an image change")
	}
	ticket.AMQExecutable = launcher
	path = provider
	if !providerExecConfirmed(ticket) {
		t.Fatal("provider image was not accepted")
	}
	path = "/bin/sleep"
	if !providerExecConfirmed(ticket) {
		t.Fatal("a later exec in the same provider process was not accepted")
	}
	ticket.Wrapper = &Wrapper{}
	if providerExecConfirmed(ticket) {
		t.Fatal("wrapper ticket without wrapper identity was accepted")
	}
	ticket.Wrapper = nil
	ticket.ExecutionProcess = nil
	if providerExecConfirmed(ticket) || executionProofCannotSettle(ticket) {
		t.Fatal("spawn_attempted settled before acknowledgement could record execution proof")
	}
	ticket.State = ExecutionAcknowledged
	if providerExecConfirmed(ticket) || !executionProofCannotSettle(ticket) {
		t.Fatal("legacy ticket without process proof did not settle unconfirmed")
	}
}

// o5vq: spawn_attempted precedes execve, so the same AMQ process cannot prove success.
func TestReportExecutionOutcomesCaptureSpawnAttemptedAMQImage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix process proof")
	}
	dir, root := openTestRoot(t)
	lease, err := AcquireLease(root, "11111111-1111-4111-8111-111111111111")
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("codex"); err != nil {
		t.Fatal(err)
	}
	ticket, err := NewExecutionTicket(ExecutionTicketRequest{
		Handle: "codex", LaunchNonce: lease.LaunchNonce(), Mode: AdapterModeCapture, Provider: CodexProvider,
		ProjectRoot: dir, SessionRoot: dir, Cwd: dir, ProviderExecutable: "/bin/sh", AMQExecutable: "/bin/sh",
		TargetArgv: []string{"/bin/sh"}, State: ExecutionSpawnAttempted, Reason: "spawn_attempted",
	})
	if err != nil {
		t.Fatal(err)
	}
	holder, err := HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	ticket.ProviderProcess = &holder
	if err := WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	oldInspect, oldExecutable := inspectProcess, readProcessExecutable
	t.Cleanup(func() { inspectProcess, readProcessExecutable = oldInspect, oldExecutable })
	inspectProcess = func(pid int) processInfo {
		return processInfo{PID: pid, Running: true, StartToken: holder.ProcessStart, BootID: holder.BootID}
	}
	readProcessExecutable = func(int) (string, error) { return ticket.AMQExecutable, nil }
	result := ReconcileResult{
		Outcome: OutcomeCreated, Backend: LauncherTMux,
		Agents:          []AgentReconcileResult{{Handle: "codex", ConversationDisposition: DispositionFresh}},
		ExecutionReport: &ExecutionReport{Seats: []ExecutionSeat{{Handle: "codex", Nonce: lease.LaunchNonce(), Resource: "tmux:v1:pane:%31"}}},
	}
	ReportExecutionOutcomes(context.Background(), root, &result, 50*time.Millisecond)
	if result.AggregateCode != 6 || result.Agents[0].Code != 6 || result.Agents[0].Reason != "execution_unconfirmed" {
		t.Fatalf("pre-exec AMQ image was accepted as provider execution: %+v aggregate=%d", result.Agents[0], result.AggregateCode)
	}
	if current, err := LoadExecutionTicket(root, "codex"); err != nil || current.ProviderProcess == nil {
		t.Fatalf("capture process proof changed: %+v, %v", current, err)
	}
}

func TestReportExecutionOutcomesRereadsEachSeatWithinOneDeadline(t *testing.T) {
	dir, root := openTestRoot(t)
	lease, err := AcquireLease(root, "11111111-1111-4111-8111-111111111111")
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("claude", "codex"); err != nil {
		t.Fatal(err)
	}
	ticket, err := NewExecutionTicket(ExecutionTicketRequest{
		Handle: "claude", LaunchNonce: lease.LaunchNonce(), Mode: AdapterModeMint, Provider: ClaudeProvider,
		ProjectRoot: dir, SessionRoot: dir, Cwd: dir, ProviderExecutable: "/bin/sh", AMQExecutable: "/bin/sh", TargetArgv: []string{"/bin/sh"},
		State: ExecutionAcknowledged, Reason: "child_spawn_acknowledged",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	result := ReconcileResult{Outcome: OutcomeCreated, Backend: LauncherTMux, Agents: []AgentReconcileResult{{Handle: "claude"}, {Handle: "codex"}}, ExecutionReport: &ExecutionReport{Seats: []ExecutionSeat{{Handle: "claude", Nonce: lease.LaunchNonce(), Resource: "tmux:v1:pane:%1"}, {Handle: "codex", Nonce: lease.LaunchNonce(), Resource: "tmux:v1:pane:%2"}}}}
	codex := ticket
	codex.Handle = "codex"
	if err := WriteExecutionTicket(root, lease, codex); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	ReportExecutionOutcomes(context.Background(), root, &result, 2*time.Second)
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("two-seat reread took %v", elapsed)
	}
	for _, agent := range result.Agents {
		if agent.Code != 6 || agent.Reason != "execution_unconfirmed" {
			t.Fatalf("legacy proof result = %+v", agent)
		}
	}
}

func TestReportExecutionOutcomes(t *testing.T) {
	const (
		nonce = "019c5a10-75d8-7eef-8db7-5ee77f70e8a1"
		old   = "019c5a10-75d8-7eef-8db7-5ee77f70e8a2"
		pane  = "tmux:v1:pane:%31"
	)
	for _, test := range []struct {
		name        string
		state       ExecutionState
		mode        AdapterMode
		reason      string
		ticketNonce string
		unreadable  bool
		wantCode    int
		wantReason  string
	}{
		{name: "acknowledged without exec proof is unconfirmed", state: ExecutionAcknowledged, mode: AdapterModeMint, ticketNonce: nonce, wantCode: 6, wantReason: "execution_unconfirmed"},
		{name: "capture spawn attempted is unconfirmed", state: ExecutionSpawnAttempted, mode: AdapterModeCapture, ticketNonce: nonce, wantCode: 6, wantReason: "execution_unconfirmed"},
		{name: "spawn failed", state: ExecutionPending, mode: AdapterModeMint, reason: "spawn_failed", ticketNonce: nonce, wantCode: 1, wantReason: "spawn_failed"},
		{name: "pending is unconfirmed", state: ExecutionPending, mode: AdapterModeMint, ticketNonce: nonce, wantCode: 6, wantReason: "execution_unconfirmed"},
		{name: "unreadable is unconfirmed", unreadable: true, mode: AdapterModeMint, ticketNonce: nonce, wantCode: 6, wantReason: "execution_unconfirmed"},
		{name: "earlier generation acknowledged is unconfirmed", state: ExecutionAcknowledged, mode: AdapterModeMint, ticketNonce: old, wantCode: 6, wantReason: "execution_unconfirmed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir, root := openTestRoot(t)
			if test.unreadable {
				path := ExecutionTicketPath(dir, "claude")
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				lease, err := AcquireLease(root, test.ticketNonce)
				if err != nil {
					t.Fatal(err)
				}
				if err := lease.LockHandles("claude"); err != nil {
					t.Fatal(err)
				}
				reason := test.reason
				switch test.state {
				case ExecutionAcknowledged:
					reason = "child_spawn_acknowledged"
				case ExecutionSpawnAttempted:
					reason = "spawn_attempted"
				}
				ticket, err := NewExecutionTicket(ExecutionTicketRequest{
					Handle: "claude", LaunchNonce: test.ticketNonce, Mode: test.mode, Provider: ClaudeProvider,
					ProjectRoot: dir, SessionRoot: dir, Cwd: dir, ProviderExecutable: "/bin/sh", AMQExecutable: "/bin/sh",
					TargetArgv: []string{"/bin/sh"}, State: test.state, Reason: reason,
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := WriteExecutionTicket(root, lease, ticket); err != nil {
					t.Fatal(err)
				}
				if err := lease.Release(); err != nil {
					t.Fatal(err)
				}
			}
			result := ReconcileResult{
				Outcome: OutcomeCreated, Backend: LauncherTMux,
				Agents:          []AgentReconcileResult{{Handle: "claude", ConversationDisposition: DispositionFresh}},
				ExecutionReport: &ExecutionReport{Seats: []ExecutionSeat{{Handle: "claude", Nonce: nonce, Layout: nonce, Resource: pane}}},
			}
			ReportExecutionOutcomes(context.Background(), root, &result, 50*time.Millisecond)
			agent := result.Agents[0]
			if agent.Code != test.wantCode || agent.Reason != test.wantReason || result.AggregateCode != test.wantCode {
				t.Fatalf("agent=%+v aggregate=%d, want code=%d reason=%q", agent, result.AggregateCode, test.wantCode, test.wantReason)
			}
			if test.wantCode != 0 && agent.ConversationDisposition != DispositionDegraded {
				t.Fatalf("failure disposition = %q, want degraded", agent.ConversationDisposition)
			}
		})
	}
}

// Field finding agent-message-queue-rtwv: when the program in a new pane ended
// before it confirmed, the launch waited for the complete deadline and then
// named no cause.
func TestLaunchReportsEndedPaneProgram(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("tmux does not run on Windows")
	}
	for _, test := range []struct {
		name   string
		closed bool
		want   string
	}{
		{name: "retained pane", want: "the program in pane %1 ended with exit status 3; last lines: claude: unknown option | token=***"},
		{name: "closed pane", closed: true, want: "pane %1 is gone: its program ended, or the pane was closed; tmux kept no exit status or text"},
	} {
		t.Run(test.name, func(t *testing.T) {
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			backend := NewTmuxBackend(binary)
			backend.getenv = func(string) string { return "" }
			var session string
			backend.run = func(_ context.Context, args ...string) (string, error) {
				last := args[len(args)-1]
				switch args[0] {
				case "-V":
					return "tmux 3.4", nil
				case "has-session":
					return "", tmuxTestExitError(1)
				case "new-session":
					session = args[slices.Index(args, "-s")+1]
					return "$1|@1|%1", nil
				case "display-message":
					return "123|456", nil
				case "capture-pane":
					return "\x1b[31mclaude: unknown option\x1b[0m\ntoken=hunter2-hunter2\n\n\nPane is dead (status 3, Fri Dec 25 09:14:35 2026)\n", nil
				case "list-panes":
					switch {
					case !strings.Contains(last, "pane_dead"):
						return "$1|" + session + "|%1|claude", nil
					case test.closed:
						return "no server running on " + backend.socketPath() + "\n", tmuxTestExitError(1)
					default:
						return "123|456|%1|1|3|\n", nil
					}
				}
				return "", nil
			}
			req := reconcileFixture(t, backend)
			req.HostIdentity = backend.Detect().HostIdentity
			req.AMQPath = binary
			result, err := Reconcile(req)
			if err != nil || result.Outcome != OutcomeCreated {
				t.Fatalf("launch = %+v, %v", result, err)
			}
			before, err := LoadExecutionTicket(req.Root, "claude")
			if err != nil {
				t.Fatal(err)
			}
			// The context only ends the wait of a launch that does not see the pane.
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			ReportExecutionOutcomes(ctx, req.Root, &result, ExecutionOutcomeDeadline)
			if ctx.Err() != nil {
				t.Error("the launch waited although the program had ended")
			}
			agent := result.Agents[0]
			if agent.Code != 6 || agent.Reason != "execution_unconfirmed" || result.AggregateCode != 6 || result.Reason != "execution_unconfirmed" {
				t.Errorf("ended program changed the action-required result: %+v", result)
			}
			if agent.DebugDetail != test.want || result.Detail != "seat claude: "+test.want {
				t.Errorf("cause = %q, detail = %q, want %q", agent.DebugDetail, result.Detail, test.want)
			}
			// Seat add prints this command.
			want := "cd " + shellQuote(req.ProjectRoot) + " && amq launch close --session collab && amq launch --session collab --launcher tmux --allow-fresh-fallback"
			if result.Restart == nil || result.Restart.Command != want {
				t.Errorf("restart = %+v, want command %q", result.Restart, want)
			}
			if after, err := LoadExecutionTicket(req.Root, "claude"); err != nil || !reflect.DeepEqual(after, before) {
				t.Errorf("the launch changed the ticket: %+v, %v", after, err)
			}
		})
	}
}

type endedProgramBackend struct {
	*reconcileBackend
	ended map[string]programEnd
}

func (b endedProgramBackend) endedPrograms(context.Context, BindingRecord, []string) map[string]programEnd {
	return b.ended
}

// Review finding of PR 2979: a second launch attached to a pane that tmux kept
// after its program ended, and called the seat resumed.
func TestLaunchDoesNotAttachToEndedProgram(t *testing.T) {
	const cause = "the program in pane %2 ended with exit status 3"
	closeAndLaunch := func(project string) string {
		return "cd " + shellQuote(project) + " && amq launch close --session collab && amq launch --session collab --launcher tmux"
	}
	for _, test := range []struct {
		name    string
		ended   []string
		stale   bool
		missing bool
		fresh   bool
		recover bool
		want    func(project string) string
	}{
		{name: "beside a living seat", ended: []string{"%2"}, want: func(project string) string {
			return "correct the cause; codex cannot keep its saved conversation next to a running agent and starts a new one (to keep the conversation of codex, end the other agents of the session and run " + closeAndLaunch(project) + " instead); then run tmux -S instance:test kill-pane -t %2 && amq launch seat replace --session collab --handle codex"
		}},
		{name: "no living seat", ended: []string{"%1", "%2"}, want: func(project string) string {
			return "correct the cause; claude starts with its saved conversation; codex starts with its saved conversation; then run " + closeAndLaunch(project)
		}},
		// Finding agent-message-queue-ty7i: a seat without a saved conversation is
		// not in the resume plan, so its dead pane had no cause and launch attached.
		{name: "no saved conversation beside a living seat", ended: []string{"%2"}, stale: true, want: func(string) string {
			return "correct the cause; codex has no saved conversation and starts a new one; then run tmux -S instance:test kill-pane -t %2 && amq launch seat replace --session collab --handle codex"
		}},
		{name: "no saved conversation and no living seat", ended: []string{"%1", "%2"}, stale: true, want: func(project string) string {
			return "correct the cause; claude starts with its saved conversation; codex has no saved conversation and starts a new one; then run " + closeAndLaunch(project) + " --allow-fresh-fallback"
		}},
		// Review finding: a fresh resume policy hid the saved conversation, because
		// the text came from the launch plan.
		{name: "fresh policy beside a living seat", ended: []string{"%2"}, fresh: true, want: func(string) string {
			return "correct the cause; codex cannot keep its saved conversation next to a running agent and starts a new one; then run tmux -S instance:test kill-pane -t %2 && amq launch seat replace --session collab --handle codex"
		}},
		{name: "fresh policy and no living seat", ended: []string{"%1", "%2"}, fresh: true, want: func(project string) string {
			return "correct the cause; claude starts with its saved conversation; codex starts a new conversation, because its resume_policy is fresh; then run " + closeAndLaunch(project)
		}},
		// Finding agent-message-queue-ty7i: the preview named a command, and the
		// launch only "missing bound pane or saved conversation".
		{name: "no saved conversation with recovery on", ended: []string{"%2"}, stale: true, recover: true, want: func(string) string {
			return "correct the cause; codex has no saved conversation and starts a new one; then run amq launch seat replace --session collab --handle codex"
		}},
		// Review finding: the replacement plans each declared agent, so it always
		// refused beside one that is not installed.
		{name: "beside an agent that is not installed", ended: []string{"%2"}, missing: true, want: func(project string) string {
			return "correct the cause and end the other agents of the session, because amq launch seat replace cannot plan each declared agent; codex starts a new conversation if AMQ cannot resume the saved one; then run " + closeAndLaunch(project) + " --allow-fresh-fallback"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := endedProgramBackend{&reconcileBackend{name: LauncherTMux, inspect: InspectPresent}, map[string]programEnd{}}
			for _, pane := range test.ended {
				backend.ended[tmuxPaneResource(pane)] = programEnd{cause: cause, paneOpen: true}
			}
			req := reconcileFixture(t, backend)
			req.Config.Agents = append(req.Config.Agents, ProjectAgentConfig{Handle: "codex", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled})
			req.OnLive = map[string]string{"claude": OnLiveKeep, "codex": OnLiveKeep}
			if test.missing {
				req.Config.Agents = append(req.Config.Agents, ProjectAgentConfig{Handle: "grok", Adapter: GrokProvider, Command: []string{GrokProvider}, ResumePolicy: ResumeEnabled})
				req.Adapters[GrokProvider] = reconcileAdapter{name: GrokProvider, mode: AdapterModeMint, reason: "executable_not_found"}
			}
			req.Config.RecoverExitedSeats = test.recover
			if test.fresh {
				req.Config.Agents[1].ResumePolicy = ResumeFresh
			}
			for _, handle := range []string{"claude", "codex"} {
				if test.stale && handle == "codex" {
					writeReconcileConversation(t, req, ConversationRecord{Version: ConversationVersion, Handle: handle, State: CaptureStale, Reason: "test", LaunchNonce: testLaunchNonce})
					continue
				}
				writeReconcileConversation(t, req, ConversationRecord{
					Version: ConversationVersion, Handle: handle, State: CaptureReady,
					Identity: ConversationIdentity{Provider: "claude", ID: testConversationID}, LaunchNonce: testLaunchNonce,
					ExecutionEvidence: reconcileExecutionEvidence(backend.reconcileBackend, testLaunchNonce),
				})
			}
			lease, err := AcquireLease(req.Root, testLaunchNonce)
			if err != nil {
				t.Fatal(err)
			}
			detected := backend.Detect()
			if err := WriteBinding(req.Root, lease, BindingRecord{
				Version: BindingVersion, Backend: LauncherTMux, HostIdentity: detected.HostIdentity, InstanceIdentity: detected.InstanceIdentity,
				Profile: detected.Profile.Identity(), LaunchNonce: testLaunchNonce,
				Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{
					{OpaqueID: tmuxSessionResource("$1", "team")},
					{OpaqueID: tmuxPaneResource("%1"), Agent: "claude"}, {OpaqueID: tmuxPaneResource("%2"), Agent: "codex"},
				}},
			}); err != nil {
				t.Fatal(err)
			}
			if err := lease.Release(); err != nil {
				t.Fatal(err)
			}
			result, err := Reconcile(req)
			if err != nil {
				t.Fatal(err)
			}
			// Review finding: the preview said that the launch would attach.
			preview := req
			preview.DryRun = true
			previewed, err := Reconcile(preview)
			if err != nil {
				t.Fatal(err)
			}
			if previewed.Outcome != result.Outcome || previewed.Detail != result.Detail || previewed.Remedy != result.Remedy {
				t.Errorf("preview = %+v, want the refusal of the launch", previewed)
			}
			if result.AggregateCode != 6 || result.Outcome != OutcomeActionRequired || !strings.Contains(result.Detail, "seat codex: "+cause) || backend.focuses+backend.creates+backend.closes != 0 {
				t.Errorf("launch = %+v, focuses=%d creates=%d closes=%d", result, backend.focuses, backend.creates, backend.closes)
			}
			if want := test.want(req.ProjectRoot); result.Remedy != want {
				t.Errorf("remedy = %q, want %q", result.Remedy, want)
			}
			for i, agent := range result.Agents[:2] {
				code, decision := 0, SeatKept
				if slices.Contains(test.ended, fmt.Sprintf("%%%d", i+1)) {
					code, decision = 6, SeatRefused
				}
				if agent.Code != code || len(result.Seats) != 2 || result.Seats[i].Decision != decision {
					t.Errorf("seat %s = %+v in %+v, want code %d and %s", agent.Handle, agent, result.Seats, code, decision)
				}
			}
		})
	}
}

// Review finding agent-message-queue-rtwv: when one program had ended and
// another seat was unconfirmed, the error text named only the ended seat.
func TestLaunchNamesEachUnconfirmedSeatWhenOneProgramEnded(t *testing.T) {
	_, root := openTestRoot(t)
	result := ReconcileResult{
		Outcome: OutcomeCreated, Backend: LauncherTMux,
		Agents: []AgentReconcileResult{{Handle: "claude"}, {Handle: "codex"}},
		ExecutionReport: &ExecutionReport{
			Seats: []ExecutionSeat{{Handle: "claude", Resource: "tmux:v1:pane:%1"}, {Handle: "codex", Resource: "tmux:v1:pane:%2"}},
			endedPrograms: func(context.Context, []string) map[string]programEnd {
				return map[string]programEnd{"tmux:v1:pane:%2": {cause: "the program in pane %2 ended"}}
			},
		},
	}
	ReportExecutionOutcomes(context.Background(), root, &result, 50*time.Millisecond)
	want := "seat claude: pane tmux:v1:pane:%1 has not confirmed provider execution; inspect that pane; seat codex: the program in pane %2 ended"
	if result.Detail != want {
		t.Errorf("detail = %q, want %q", result.Detail, want)
	}
}

// fakeProgram is the program of one seat. It runs the provider from starts on
// and is gone from ends on; zero ends means that it lives. AMQ could not execute
// a program with notExecuted.
type fakeProgram struct {
	handle       string
	notExecuted  bool
	starts, ends time.Duration
}

// startedPrograms writes an acknowledged ticket for each program, in panes %1,
// %2 and so on. The clock of the programs starts at the first look.
func startedPrograms(t *testing.T, programs []fakeProgram) (*fsq.DeliveryRoot, ReconcileResult) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Unix process proof")
	}
	dir, root := openTestRoot(t)
	lease, err := AcquireLease(root, "11111111-1111-4111-8111-111111111111")
	if err != nil {
		t.Fatal(err)
	}
	base, err := HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	var handles []string
	for _, program := range programs {
		handles = append(handles, program.handle)
	}
	if err := lease.LockHandles(handles...); err != nil {
		t.Fatal(err)
	}
	result := ReconcileResult{Outcome: OutcomeCreated, Backend: LauncherTMux, ExecutionReport: &ExecutionReport{}}
	for i, handle := range handles {
		ticket, err := NewExecutionTicket(ExecutionTicketRequest{
			Handle: handle, LaunchNonce: lease.LaunchNonce(), Mode: AdapterModeMint, Provider: ClaudeProvider,
			ProjectRoot: dir, SessionRoot: dir, Cwd: dir, ProviderExecutable: "/bin/sh", AMQExecutable: "/bin/sh", TargetArgv: []string{"/bin/sh"},
			State: ExecutionAcknowledged, Reason: "child_spawn_acknowledged",
		})
		if err != nil {
			t.Fatal(err)
		}
		holder := base
		holder.PID += i
		ticket.ExecutionProcess, ticket.LauncherExecutableIdentity, ticket.ProviderExecutableIdentity = &holder, "launcher", "provider"
		if programs[i].notExecuted {
			ticket.State, ticket.Reason, ticket.ExecutionProcess = ExecutionPending, "spawn_failed", nil
		}
		if err := WriteExecutionTicket(root, lease, ticket); err != nil {
			t.Fatal(err)
		}
		result.Agents = append(result.Agents, AgentReconcileResult{Handle: handle})
		result.ExecutionReport.Seats = append(result.ExecutionReport.Seats, ExecutionSeat{
			Handle: handle, Nonce: lease.LaunchNonce(), Resource: fmt.Sprintf("tmux:v1:pane:%%%d", i+1),
		})
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	oldInspect, oldExecutable := inspectProcess, readProcessExecutable
	t.Cleanup(func() { inspectProcess, readProcessExecutable = oldInspect, oldExecutable })
	firstLook := sync.OnceValue(time.Now)
	inspectProcess = func(pid int) processInfo {
		age, ends := time.Since(firstLook()), programs[pid-base.PID].ends
		return processInfo{PID: pid, Running: ends == 0 || age < ends, StartToken: base.ProcessStart, BootID: base.BootID}
	}
	readProcessExecutable = func(pid int) (string, error) {
		if time.Since(firstLook()) < programs[pid-base.PID].starts {
			return "/bin/sh", nil
		}
		return "/bin/sleep", nil
	}
	return root, result
}

// Review findings agent-message-queue-rtwv: when the provider had started and
// then ended, the launch did not ask the backend and named no cause. The
// backend can hang, so the launch does not ask it about a confirmed seat.
func TestLaunchNamesCauseWhenStartedProviderEnded(t *testing.T) {
	root, result := startedPrograms(t, []fakeProgram{{handle: "claude"}, {handle: "codex", ends: -1}})
	const cause = "the program in pane %2 ended with exit status 2"
	var asked [][]string
	result.ExecutionReport.endedPrograms = func(_ context.Context, resources []string) map[string]programEnd {
		asked = append(asked, resources)
		return map[string]programEnd{"tmux:v1:pane:%2": {cause: cause}}
	}
	synctest.Test(t, func(t *testing.T) {
		ReportExecutionOutcomes(t.Context(), root, &result, 2*time.Second)
	})
	if want := [][]string{{"tmux:v1:pane:%2"}}; !reflect.DeepEqual(asked, want) {
		t.Errorf("asked the backend about %q, want %q", asked, want)
	}
	if result.Agents[0].Code != 0 || result.Agents[1].Code != 6 || result.Agents[1].DebugDetail != cause || result.Detail != "seat codex: "+cause {
		t.Errorf("result = %+v", result)
	}
}

// Review finding: the launch did not ask the backend about a pane whose program
// could not execute, so seat add named a command that did not help.
func TestLaunchNamesRestartWhenProgramDidNotExecute(t *testing.T) {
	for _, test := range []struct {
		paneOpen bool
		detail   string
	}{
		{paneOpen: true, detail: "inspect that pane for the cause"},
		// Finding agent-message-queue-ty7i: the text sent the reader to a pane that
		// did not exist.
		{detail: "pane %2 reported that the provider could not execute, and the pane is gone; run the provider yourself to see the cause"},
	} {
		root, result := startedPrograms(t, []fakeProgram{{handle: "claude"}, {handle: "codex", notExecuted: true}})
		result.ExecutionReport.endedPrograms = func(_ context.Context, resources []string) map[string]programEnd {
			if !slices.Equal(resources, []string{"tmux:v1:pane:%2"}) {
				t.Errorf("asked the backend about %q", resources)
			}
			return map[string]programEnd{"tmux:v1:pane:%2": {cause: "ended", paneOpen: test.paneOpen}}
		}
		var ended []ExecutionSeat
		result.ExecutionReport.restartEnded = func(seats []ExecutionSeat) SeatRestart {
			ended = seats
			return SeatRestart{Advice: "correct the cause; then", Command: "replace codex"}
		}
		synctest.Test(t, func(t *testing.T) {
			ReportExecutionOutcomes(t.Context(), root, &result, ExecutionOutcomeDeadline)
		})
		if len(ended) != 1 || ended[0].Handle != "codex" || result.Restart == nil || result.Remedy != "correct the cause; then run replace codex" {
			t.Errorf("ended = %+v, restart = %+v, remedy = %q", ended, result.Restart, result.Remedy)
		}
		if agent := result.Agents[1]; agent.Code != 1 || agent.Reason != "spawn_failed" || !strings.HasSuffix(agent.DebugDetail, test.detail) {
			t.Errorf("seat = %+v, want spawn_failed and %q", agent, test.detail)
		}
	}
}

// Field finding agent-message-queue-nsdb: launch saw the provider run once and
// reported a success, although the provider ended with an error a moment later.
// Review findings on that fix: the second look at a seat waited for the last
// seat, and the text without a cause named no pane that tmux knows.
func TestLaunchReportsProgramThatEndsRightAfterItsStart(t *testing.T) {
	// The program of pi ended later than one second after its start.
	mixed := []fakeProgram{
		{handle: "claude", starts: 2 * time.Second},
		{handle: "codex", ends: 300 * time.Millisecond},
		{handle: "pi", ends: 1500 * time.Millisecond},
	}
	const cause = "the program in pane %2 ended with exit status 3"
	for _, test := range []struct {
		name     string
		programs []fakeProgram
		observe  func(context.Context, []string) map[string]programEnd
		codes    []int
		detail   string
		longest  time.Duration
	}{
		{
			name: "backend sees the end", programs: mixed, codes: []int{0, 6, 0}, detail: "seat codex: " + cause, longest: 3 * time.Second,
			observe: func(_ context.Context, resources []string) map[string]programEnd {
				if slices.Contains(resources, "tmux:v1:pane:%2") {
					return map[string]programEnd{"tmux:v1:pane:%2": {cause: cause}}
				}
				return nil
			},
		},
		{
			name: "backend knows no cause", programs: mixed, codes: []int{0, 6, 0}, longest: 3 * time.Second,
			detail:  "seat codex: the program in pane %2 ended right after its start; inspect that pane",
			observe: func(context.Context, []string) map[string]programEnd { return nil },
		},
		{name: "backend cannot see the end", programs: mixed, codes: []int{0, 0, 0}, longest: 2 * time.Second},
		{
			name: "each seat has its own second", codes: []int{0, 0}, longest: 1900 * time.Millisecond,
			programs: []fakeProgram{
				{handle: "claude", ends: 1500 * time.Millisecond},
				{handle: "codex", starts: 900 * time.Millisecond},
			},
			observe: func(context.Context, []string) map[string]programEnd { return nil },
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, result := startedPrograms(t, test.programs)
			result.ExecutionReport.endedPrograms = test.observe
			var took time.Duration
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				ReportExecutionOutcomes(t.Context(), root, &result, ExecutionOutcomeDeadline)
				took = time.Since(start)
			})
			var codes []int
			for _, agent := range result.Agents {
				codes = append(codes, agent.Code)
			}
			if !slices.Equal(codes, test.codes) || result.AggregateCode != slices.Max(test.codes) || result.Detail != test.detail {
				t.Errorf("result = %+v, want codes %v and detail %q", result, test.codes, test.detail)
			}
			if took > test.longest {
				t.Errorf("the launch took %v, want at most %v", took, test.longest)
			}
		})
	}
}
