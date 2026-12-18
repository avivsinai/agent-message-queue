package launch

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// k58q: only this run's matching ticket may settle a newly opened seat.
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
		{name: "acknowledged executes", state: ExecutionAcknowledged, mode: AdapterModeMint, ticketNonce: nonce},
		{name: "capture spawn attempted executes", state: ExecutionSpawnAttempted, mode: AdapterModeCapture, ticketNonce: nonce},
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
				if test.state == ExecutionAcknowledged {
					reason = "child_spawn_acknowledged"
				} else if test.state == ExecutionSpawnAttempted {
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
