package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
	"github.com/avivsinai/agent-message-queue/internal/remote/machinecred"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func TestTeamCreateStartLinksConfiguredPhone(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	t.Setenv(binding.EnvPath, filepath.Join(os.Getenv("HOME"), ".amq", "remote", "binding.json"))
	amqHome := amqhome.Under(os.Getenv("HOME"))
	if err := os.MkdirAll(amqHome, 0o700); err != nil {
		t.Fatal(err)
	}
	pub, err := machinecred.Mint(amqHome)
	if err != nil {
		t.Fatal(err)
	}
	var owner [32]byte
	owner[31] = 7
	tag, err := bodykey.SignAuthTag(owner, pub, bodykey.MachineConditions(time.Now().Add(time.Hour).Unix()))
	if err != nil {
		t.Fatal(err)
	}
	grant, err := machinecred.EncodeGrant(pub, "wss://relay.example", *tag)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := machinecred.Enroll(amqHome, grant); err != nil {
		t.Fatal(err)
	}
	holder, err := internallaunch.HolderOf(os.Getpid())
	if err != nil {
		t.Skip("no process identity on this platform")
	}
	ops := newTeamTestOperations(t, f.base, false, &f.applyCall)
	baseApply := ops.apply
	ops.apply = func(ctx context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
		applied, err := baseApply(ctx, request)
		if err != nil {
			return applied, err
		}
		sessionRoot := request.Prepare.Target.SessionRoot
		id, err := fsq.SnapshotDeliveryRoot(sessionRoot)
		if err != nil {
			return applied, err
		}
		root, err := fsq.OpenDeliveryRoot(sessionRoot, id)
		if err != nil {
			return applied, err
		}
		defer func() { _ = root.Close() }()
		const nonce = "11111111-1111-4111-8111-111111111111"
		lease, err := internallaunch.AcquireLease(root, nonce)
		if err != nil {
			return applied, err
		}
		defer func() { _ = lease.Release() }()
		binDir := t.TempDir()
		fakeClaude := filepath.Join(binDir, "claude")
		if err := os.WriteFile(fakeClaude, []byte("#!/bin/sh\n"), 0o700); err != nil {
			return applied, err
		}
		fakeAMQ := filepath.Join(binDir, "amq")
		if err := os.WriteFile(fakeAMQ, []byte("#!/bin/sh\n"), 0o700); err != nil {
			return applied, err
		}
		var runnable []string
		for _, obs := range applied.Observations {
			if obs.Runnable {
				runnable = append(runnable, obs.Handle)
			}
		}
		if err := lease.LockHandles(runnable...); err != nil {
			return applied, err
		}
		for _, obs := range applied.Observations {
			if !obs.Runnable {
				continue
			}
			ticket, err := internallaunch.NewExecutionTicket(internallaunch.ExecutionTicketRequest{
				Handle:             obs.Handle,
				LaunchNonce:        nonce,
				Mode:               internallaunch.AdapterModeMint,
				Provider:           internallaunch.ClaudeProvider,
				Backend:            internallaunch.LauncherTMux,
				Profile:            internallaunch.TmuxProfile().Identity(),
				ProjectRoot:        f.project,
				SessionRoot:        sessionRoot,
				Cwd:                f.project,
				ProviderExecutable: fakeClaude,
				AMQExecutable:      fakeAMQ,
				TargetArgv:         []string{fakeClaude},
				State:              internallaunch.ExecutionAcknowledged,
				Reason:             "running",
			})
			if err != nil {
				return applied, err
			}
			ticket.ProviderProcess = &holder
			if err := internallaunch.WriteExecutionTicket(root, lease, ticket); err != nil {
				return applied, err
			}
		}
		return applied, nil
	}
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, f.answer, ops, func(context.Context) bool { return true })
	if result.Indeterminate || result.Reason != "" || f.applyCall != 1 {
		t.Fatalf("Start result = %+v, apply calls = %d", result, f.applyCall)
	}

	all, err := binding.List()
	if err != nil || len(all) != 2 {
		t.Fatalf("phone bindings = %+v, %v", all, err)
	}
	handles := []string{all[0].Handle, all[1].Handle}
	slices.Sort(handles)
	if !slices.Equal(handles, []string{"alpha-1", "alpha-lead"}) {
		t.Fatalf("phone binding handles = %v", handles)
	}
	for _, b := range all {
		if !b.Mailbox() || b.Root != filepath.Join(f.base, "alpha") || b.Harness != "claude" || b.Holder != holder {
			t.Fatalf("phone binding = %+v, want holder %+v", b, holder)
		}
	}
	roster, err := config.LoadConfig(filepath.Join(f.base, "alpha", "meta", "config.json"))
	if err != nil || !slices.Contains(roster.Agents, "buzz") {
		t.Fatalf("child roster = %+v, %v", roster, err)
	}
}
