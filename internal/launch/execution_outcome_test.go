package launch

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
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
