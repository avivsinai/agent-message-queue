//go:build darwin || linux

package launch

import (
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Regression (#2796 review): an acknowledged mint provider that
// fails exec must retain the existing plain-rerun and abandon-failed recovery.
func TestFailedProviderExecCanBeAbandoned(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	dir, err := closeStateDir(f.req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writeLastClose(dir, testLaunchNonce); err != nil {
		t.Fatal(err)
	}
	_ = dir.Close()
	_, _, digest, _, _, err := buildSeatReplaceFreshPlan(f.req, f.req.Config, f.req.AMQPath, testConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: digest}); err != nil {
		t.Fatal(err)
	}
	var nonce string
	f.onRespawn = func(pane, n string) string {
		v := f.panes[pane]
		v.generation = n
		v.dead = true
		v.deadTime = "99999"
		nonce = n
		return "dispatched"
	}
	if res := ReplaceSeat(f.req); res.ExitCode != 6 || res.Reason != "seat_replace_exited_unconfirmed" {
		t.Fatalf("initial replacement = %+v", res)
	}

	// Drive the real acknowledge and provider-exec revert transitions.
	lease, err := AcquireLease(f.req.Root, nonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("coder"); err != nil {
		t.Fatal(err)
	}
	if _, err := CompareAndSwapExecutionTicket(f.req.Root, lease, "coder", ExecutionPending, ExecutionSpawnAttempted, "spawn_attempted"); err != nil {
		t.Fatal(err)
	}
	if _, err := acknowledgeProviderExec(f.req.Root, lease, "coder"); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if err := RevertExecution(f.req.Root, "coder", nonce); err != nil {
		t.Fatal(err)
	}
	ticket, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil || ticket.State != ExecutionSpawnAttempted || ticket.Reason != "spawn_failed" {
		t.Fatalf("reverted ticket = %+v, %v", ticket, err)
	}

	plain := ReplaceSeat(f.req)
	if plain.ExitCode != 6 || plain.Remedy == nil || !strings.Contains(*plain.Remedy, "--abandon-failed") {
		t.Fatalf("plain rerun does not name the recovery: %+v", plain)
	}
	retained, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil || retained.LaunchNonce != nonce || !FailedSeatTicketAbandonable(retained, nonce) {
		t.Fatalf("plain rerun discarded failed evidence: %+v, %v", retained, err)
	}
	delete(f.panes, "%11")
	for _, dryRun := range []bool{true, false} {
		req := f.req
		req.DryRun = dryRun
		got := ReplaceSeat(req)
		if got.ExitCode != 6 || got.Reason != "seat_replace_unfinished" || journalPresent(f.req.Root) {
			t.Fatalf("plain vanished-pane rerun (dry-run %v) = %+v, journal=%v", dryRun, got, journalPresent(f.req.Root))
		}
	}
	abandon := f.req
	abandon.AbandonFailed = true
	abandon.DryRun = true
	if got := ReplaceSeat(abandon); got.ExitCode != 0 || got.Outcome != "would_abandon_failed" {
		t.Fatalf("abandon-failed after provider exec failure = %+v", got)
	}
}

func journalPresent(root *fsq.DeliveryRoot) bool {
	_, present, err := loadOptionalJournal(root)
	return err == nil && present
}

func failProviderExecForTest(t *testing.T, root *fsq.DeliveryRoot, handle string, seatNonce ...string) {
	t.Helper()
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil || ticket.State != ExecutionPending && ticket.State != ExecutionAcknowledged {
		t.Fatalf("execution ticket = %+v, %v", ticket, err)
	}
	lease, err := AcquireLease(root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	if ticket.State == ExecutionPending {
		if _, err := CompareAndSwapExecutionTicket(root, lease, handle, ExecutionPending, ExecutionSpawnAttempted, "spawn_attempted"); err != nil {
			t.Fatal(err)
		}
		if _, err := acknowledgeProviderExec(root, lease, handle); err != nil {
			t.Fatal(err)
		}
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if err := RevertExecution(root, handle, ticket.LaunchNonce); err != nil {
		t.Fatal(err)
	}
	if len(seatNonce) > 0 && ticket.LaunchNonce != seatNonce[0] {
		lease, err := AcquireLease(root, seatNonce[0])
		if err != nil {
			t.Fatal(err)
		}
		if err := lease.LockHandles(handle); err != nil {
			t.Fatal(err)
		}
		ticket, err = LoadExecutionTicket(root, handle)
		if err != nil {
			t.Fatal(err)
		}
		ticket.LaunchNonce = seatNonce[0]
		if err := WriteExecutionTicket(root, lease, ticket); err != nil {
			t.Fatal(err)
		}
		conv, err := LoadConversation(root, handle)
		if err != nil {
			t.Fatal(err)
		}
		conv.LaunchNonce = seatNonce[0]
		if err := WriteConversation(root, lease, conv); err != nil {
			t.Fatal(err)
		}
		if err := lease.Release(); err != nil {
			t.Fatal(err)
		}
	}
}
