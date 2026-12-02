//go:build darwin || linux

package machinecred

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
)

// Unchanged loads reuse a verified answer; a replaced grant verifies again.
func TestMemoReusesVerifiedCredentialUntilReplacement(t *testing.T) {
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
	first, err := m.Load(agent)
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.Load(agent)
	if err != nil {
		t.Fatal(err)
	}
	if checks != 1 || first.Tag.OwnerPubKey != second.Tag.OwnerPubKey {
		t.Fatalf("two unchanged loads verified %d times; want one", checks)
	}
	// agent-message-queue-kpsu: retain only the latest successful listing.
	m.Retain(nil)
	if _, err := m.Load(agent); err != nil {
		t.Fatal(err)
	}
	if checks != 2 {
		t.Fatalf("a removed entry was retained: checks = %d", checks)
	}
	grant(now.Add(2 * time.Hour).Unix())
	if _, err := m.Load(agent); err != nil {
		t.Fatal(err)
	}
	if checks != 3 {
		t.Fatalf("a replaced grant did not verify again: checks = %d", checks)
	}
}
