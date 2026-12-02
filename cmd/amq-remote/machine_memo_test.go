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

func TestKeepChecksExpiryOfAnUnchangedMemoizedGrant(t *testing.T) {
	home := t.TempDir()
	agent, err := machinecred.Mint(home)
	if err != nil {
		t.Fatal(err)
	}
	var owner [32]byte
	owner[31] = 7
	now := time.Now()
	end := now.Add(3 * time.Second).Unix()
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
	// Settle and populate this exact grant's credential memo. No replacement
	// occurs before the later expiry check.
	time.Sleep(time.Second + 100*time.Millisecond)
	memo := machinecred.NewMemo(home)
	if _, err := memo.Load(agent); err != nil {
		t.Fatal(err)
	}
	agents, err := machinecred.Agents(home)
	if err != nil || len(agents) != 1 {
		t.Fatalf("Agents = %v, %v", agents, err)
	}
	ms := &machineSet{creds: memo, stderr: io.Discard, said: map[string]string{}, selfURL: "wss://relay.example", selfAt: now}
	ms.run = &machineRun{id: buzzop.Identity{Agent: agent, RelayURL: "wss://relay.example"}, started: true, pruned: now, client: relay.NewClient(func() (relay.Config, error) { return relay.Config{}, nil })}
	if st, ok := ms.keep(agents, now); !ok || st.Code != "" {
		t.Fatalf("the current settled grant was refused: %+v", st)
	}
	ms.run.pruned = now.Add(4 * time.Second)
	ms.selfAt = now.Add(4 * time.Second)
	st, ok := ms.keep(agents, now.Add(4*time.Second))
	if !ok || st.Code != codeAuthorityExpired {
		t.Fatalf("expired unchanged cached grant was not refused: %+v, ok=%v", st, ok)
	}
}
