package machinecred

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
)

// An idle reconcile rechecks file metadata, not the same verified signature;
// a replacement and each grant's current time window still take effect.
func TestMemoReusesVerifiedCredentialAndRejectsExpiry(t *testing.T) {
	home := t.TempDir()
	agent, err := Mint(home)
	if err != nil {
		t.Fatal(err)
	}
	var owner [32]byte
	owner[31] = 7
	now := time.Now()
	grant := func(end int64) {
		t.Helper()
		tag, err := bodykey.SignAuthTag(owner, agent, bodykey.MachineConditions(end))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := EncodeGrant(agent, "wss://relay.example", *tag)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Enroll(home, raw); err != nil {
			t.Fatal(err)
		}
	}
	grant(now.Add(time.Hour).Unix())
	m := NewMemo(home)
	checks := 0
	m.verify = func(agent, owner, conditions, sig string) (bodykey.AuthTag, error) {
		checks++
		return checkTag(agent, owner, conditions, sig)
	}
	// Allow the newly-created credential's metadata to settle.
	time.Sleep(time.Second + 100*time.Millisecond)
	reconcile := func() Credential {
		t.Helper()
		agents, err := m.Agents()
		if err != nil || len(agents) != 1 {
			t.Fatalf("Agents = %v, %v", agents, err)
		}
		cred, err := m.Load(agent)
		if err != nil {
			t.Fatal(err)
		}
		return cred
	}
	first := reconcile()
	second := reconcile()
	if checks != 1 || first.Tag.OwnerPubKey != second.Tag.OwnerPubKey {
		t.Fatalf("two unchanged reconciles verified %d times; want one", checks)
	}
	if err := first.Tag.Window(now.Add(2 * time.Hour).Unix()); err == nil {
		t.Fatal("an expired retained grant still passed its time-window check")
	}
	nextEnd := now.Add(2 * time.Hour).Unix()
	grant(nextEnd)
	next := reconcile()
	if checks != 2 {
		t.Fatalf("a replaced grant did not verify again: checks = %d", checks)
	}
	end, err := next.Tag.NotAfter()
	if err != nil || end != nextEnd {
		t.Fatalf("replacement end = %d, %v; want %d", end, err, nextEnd)
	}
}
