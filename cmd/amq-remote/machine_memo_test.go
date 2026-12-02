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

func TestKeepUsesReplacedCredentialAndChecksExpiry(t *testing.T) {
	home := t.TempDir()
	agent, err := machinecred.Mint(home)
	if err != nil {
		t.Fatal(err)
	}
	var owner [32]byte
	owner[31] = 7
	now := time.Now()
	writeGrant := func(end int64) {
		t.Helper()
		tag, err := bodykey.SignAuthTag(owner, agent, bodykey.MachineConditions(end))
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
	writeGrant(now.Add(time.Hour).Unix())
	// Let the newly-written files age past the metadata-settling guard.
	time.Sleep(time.Second + 100*time.Millisecond)
	memo := machinecred.NewMemo(home)
	agents, err := machinecred.Agents(home)
	if err != nil || len(agents) != 1 {
		t.Fatalf("Agents = %v, %v", agents, err)
	}
	ms := &machineSet{creds: memo, stderr: io.Discard, said: map[string]string{}, selfURL: "wss://relay.example", selfAt: now}
	ms.run = &machineRun{id: buzzop.Identity{Agent: agent, RelayURL: "wss://relay.example"}, started: true, pruned: now, client: relay.NewClient(func() (relay.Config, error) { return relay.Config{}, nil })}
	if _, ok := ms.keep(agents, now); !ok {
		t.Fatal("the enrolled machine agent stopped")
	}
	if _, ok := ms.keep(agents, now.Add(1500*time.Millisecond)); !ok {
		t.Fatal("unchanged credentials stopped the agent")
	}
	nextEnd := now.Add(2 * time.Hour).Unix()
	writeGrant(nextEnd)
	st, ok := ms.keep(agents, now.Add(3*time.Second))
	if !ok || st.GrantNotAfter != time.Unix(nextEnd, 0).UTC().Format(time.RFC3339) {
		t.Fatalf("replacement not adopted by the next tick: %+v", st)
	}
	ms.run.pruned = now.Add(3 * time.Hour)
	ms.selfAt = now.Add(3 * time.Hour)
	st, ok = ms.keep(agents, now.Add(3*time.Hour))
	if !ok || st.Code != codeAuthorityExpired {
		t.Fatalf("expired grant was not refused: %+v, ok=%v", st, ok)
	}
}
