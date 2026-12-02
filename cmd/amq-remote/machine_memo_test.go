package main

import (
	"io"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/relay"
	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
	"github.com/avivsinai/agent-message-queue/internal/remote/machinecred"
)

func TestKeepReusesVerifiedCredentialUntilReplacementAndChecksExpiry(t *testing.T) {
	home := t.TempDir()
	agent, err := machinecred.Mint(home)
	if err != nil {
		t.Fatal(err)
	}
	var owner [32]byte
	owner[31] = 7
	writeGrant := func(notAfter int64) {
		t.Helper()
		tag, err := bodykey.SignAuthTag(owner, agent, bodykey.MachineConditions(notAfter))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := machinecred.EncodeGrant(agent, "wss://relay.example", *tag)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := machinecred.Enroll(home, raw); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	writeGrant(now.Add(time.Hour).Unix())
	checks := 0
	memo := machinecred.NewMemo(home, func(agent, owner, conditions, sig string) (bodykey.AuthTag, error) {
		checks++
		var tag bodykey.AuthTag
		// Use the real verification through a first load; subsequent loads
		// must not finish this check while the credential is unchanged.
		cred, err := machinecred.Load(home, agent)
		if err != nil {
			return tag, err
		}
		return cred.Tag, nil
	})
	// The metadata authorization deliberately re-reads for the first second.
	time.Sleep(time.Second + 100*time.Millisecond)
	agents, err := memo.Agents()
	if err != nil || len(agents) != 1 {
		t.Fatal(err)
	}
	ms := &machineSet{creds: memo, stderr: io.Discard, said: map[string]string{}, selfURL: "wss://relay.example", selfAt: now}
	ms.run = &machineRun{id: buzzop.Identity{Agent: agent, RelayURL: "wss://relay.example"}, started: true, pruned: now, client: relay.NewClient(func() (relay.Config, error) { return relay.Config{}, nil })}
	if _, ok := ms.keep(agents, now); !ok || checks != 1 {
		t.Fatalf("first keep ok=%v verifications=%d; want true,1", ok, checks)
	}
	if _, ok := ms.keep(agents, now.Add(1500*time.Millisecond)); !ok || checks != 1 {
		t.Fatalf("unchanged keep ok=%v verifications=%d; want true,1", ok, checks)
	}
	writeGrant(now.Add(2 * time.Hour).Unix())
	if _, ok := ms.keep(agents, now.Add(3*time.Second)); !ok || checks != 2 {
		t.Fatalf("replaced keep ok=%v verifications=%d; want true,2", ok, checks)
	}
	agents, err = memo.Agents()
	if err != nil {
		t.Fatal(err)
	}
	ms.run.pruned = now.Add(3 * time.Hour)
	ms.selfAt = now.Add(3 * time.Hour)
	st, ok := ms.keep(agents, now.Add(3*time.Hour))
	// keep must report expiry even if a recent credential write makes it
	// verify again rather than use its memo.
	if !ok || st.Code != codeAuthorityExpired || checks < 2 {
		t.Fatalf("expired grant kept alive: status=%+v ok=%v verifications=%d", st, ok, checks)
	}
}
