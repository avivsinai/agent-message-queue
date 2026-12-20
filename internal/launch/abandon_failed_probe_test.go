//go:build darwin || linux

package launch

import (
	"strings"
	"testing"
)

// Regression (post-merge audit of #2782): an acknowledged mint provider that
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

	// Exercise the real wrapper failure transition, not a fabricated ticket.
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
	abandon := f.req
	abandon.AbandonFailed = true
	abandon.DryRun = true
	if got := ReplaceSeat(abandon); got.ExitCode != 0 || got.Outcome != "would_abandon_failed" {
		t.Fatalf("abandon-failed after provider exec failure = %+v", got)
	}
}
