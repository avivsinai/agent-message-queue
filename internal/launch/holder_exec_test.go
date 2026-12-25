//go:build darwin || linux

package launch

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
)

// A live coop process with unverified identity is not proof of exit, even
// when its coop-exec record uses a symlinked AM_ROOT spelling.
func TestInspectManagedSeatExecHolderKeepsUnverifiedCoopProcessUnknown(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	canonicalBase := t.TempDir()
	base := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(canonicalBase, base); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "collab")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	rootID, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	baseID, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	holder.BootID = "incomparable-boot-id"
	if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
		Schema: 1, Harness: "codex", Holder: holder, StartUnix: time.Now().Unix(),
		Root: root, BaseRoot: base, Session: "collab", Me: "coder", RootID: rootID, BaseRootID: baseID,
	}); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ticket, err := NewExecutionTicket(ExecutionTicketRequest{
		Handle: "coder", LaunchNonce: "11111111-1111-4111-8111-111111111111",
		Mode: AdapterModeMint, Provider: CodexProvider, Backend: LauncherTMux, Profile: TmuxProfile().Identity(),
		ProjectRoot: base, SessionRoot: root, Cwd: base,
		ProviderExecutable: executable, AMQExecutable: executable, TargetArgv: []string{executable},
		State: ExecutionAcknowledged, Reason: "acknowledged",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, observation := InspectManagedSeatExecHolder(ticket, root, nil)
	if observation.State != ManagedExecUnknown {
		t.Fatalf("observation = %+v, want unknown for a live but unverified coop process", observation)
	}
}

// A phone-link lookup must find a live coop-exec record written through a
// symlinked AM_ROOT spelling when the seat is read through the real root.
func TestLiveSeatHolderSymlinkedSessionRoot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	canonicalBase := t.TempDir()
	base := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(canonicalBase, base); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "collab")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	canonicalRoot := filepath.Join(canonicalBase, "collab")
	rootID, err := fsq.StableTreeIdentity(canonicalRoot)
	if err != nil {
		t.Fatal(err)
	}
	baseID, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	id, err := fsq.SnapshotDeliveryRoot(canonicalRoot)
	if err != nil {
		t.Fatal(err)
	}
	dr, err := fsq.OpenDeliveryRoot(canonicalRoot, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dr.Close() })
	const nonce = "11111111-1111-4111-8111-111111111111"
	lease, err := AcquireLease(dr, nonce)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.Release() })
	if err := lease.LockHandles("coder"); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ticket, err := NewExecutionTicket(ExecutionTicketRequest{
		Handle: "coder", LaunchNonce: nonce,
		Mode: AdapterModeMint, Provider: CodexProvider, Backend: LauncherTMux, Profile: TmuxProfile().Identity(),
		ProjectRoot: canonicalBase, SessionRoot: canonicalRoot, Cwd: canonicalBase,
		ProviderExecutable: executable, AMQExecutable: executable, TargetArgv: []string{executable},
		State: ExecutionAcknowledged, Reason: "acknowledged",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(dr, lease, ticket); err != nil {
		t.Fatal(err)
	}
	holder, err := HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	startUnix, err := ProcessStartUnix(holder)
	if err != nil {
		t.Fatal(err)
	}
	if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
		Schema: 1, Harness: "codex", Holder: holder, StartUnix: startUnix,
		Root: root, BaseRoot: base, Session: "collab", Me: "coder", RootID: rootID, BaseRootID: baseID,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := LiveSeatHolder(dr, "coder")
	if err != nil || got != holder {
		t.Fatalf("LiveSeatHolder = %+v, %v; want %+v", got, err, holder)
	}
}

// The records of one seat under two spellings of its root come back in
// process-key order, so an unverified record can come before a live one. The
// live one decides the seat in either order.
func TestInspectCurrentExecEntriesLiveWinsInEitherOrder(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := filepath.Join(t.TempDir(), "collab")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	live, err := HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	startUnix, err := ProcessStartUnix(live)
	if err != nil {
		t.Fatal(err)
	}
	// A seat started in a container: another pid namespace and another pid.
	unverified := HolderIdentity{PID: 42, ProcessStart: live.ProcessStart, BootID: live.BootID, PIDNamespace: "4026532301"}
	for _, published := range []struct {
		root   string
		holder HolderIdentity
	}{{root, unverified}, {alias, live}} {
		rootID, err := fsq.StableTreeIdentity(published.root)
		if err != nil {
			t.Fatal(err)
		}
		if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
			Schema: 1, Harness: "codex", Holder: published.holder, StartUnix: startUnix,
			Root: published.root, BaseRoot: published.root, Me: "coder", RootID: rootID, BaseRootID: rootID,
		}); err != nil {
			t.Fatal(err)
		}
	}
	rootID, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := harnessidentity.ExecListCurrentSameTree(rootID, "coder")
	if err != nil || len(entries) != 2 {
		t.Fatalf("same-tree records = %d, %v; want 2", len(entries), err)
	}
	alone := map[HolderIdentity]ManagedExecState{live: ManagedExecLive, unverified: ManagedExecUnknown}
	for _, entry := range entries {
		want, known := alone[entry.Record.Holder]
		if _, observation := inspectCurrentExecEntries([]harnessidentity.ExecEntry{entry}); !known || observation.State != want {
			t.Fatalf("record of %+v alone = %+v", entry.Record.Holder, observation)
		}
	}
	for i, order := range [][]harnessidentity.ExecEntry{entries, {entries[1], entries[0]}} {
		if holder, observation := inspectCurrentExecEntries(order); observation.State != ManagedExecLive || holder != live {
			t.Fatalf("order %d: holder %+v, %+v; want live %+v", i, holder, observation, live)
		}
	}
}

func TestLiveSeatHolderTicketProcesses(t *testing.T) {
	live, err := HolderOf(os.Getpid())
	if err != nil {
		t.Skip("no process identity on this platform")
	}
	stale := live
	stale.BootID = "00000000-0000-4000-8000-000000000000"
	if live.BootID == stale.BootID {
		stale.BootID = "11111111-1111-4111-8111-111111111111"
	}

	for _, tc := range []struct {
		name    string
		backend string
		mutate  func(*ExecutionTicket)
		wantErr bool
	}{
		{
			name:    "ghostty_without_recovery_uses_provider_process",
			backend: LauncherGhostty,
			mutate: func(ticket *ExecutionTicket) {
				ticket.RecoverExitedSeat = false
				ticket.ProviderProcess = &live
			},
		},
		{
			name:    "rex_without_recovery_uses_execution_process",
			backend: LauncherRex,
			mutate: func(ticket *ExecutionTicket) {
				ticket.RecoverExitedSeat = false
				ticket.ExecutionProcess = &live
			},
		},
		{
			name:    "tmux_stock_pi_uses_provider_process",
			backend: LauncherTMux,
			mutate: func(ticket *ExecutionTicket) {
				ticket.Provider = PiProvider
				ticket.ProviderProcess = &live
			},
		},
		{
			name:    "stale_ticket_processes_fail_closed",
			backend: LauncherGhostty,
			mutate: func(ticket *ExecutionTicket) {
				ticket.ProviderProcess = &stale
				ticket.ExecutionProcess = &stale
			},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rootDir := t.TempDir()
			if err := fsq.EnsureRootDirs(rootDir); err != nil {
				t.Fatal(err)
			}
			if err := fsq.EnsureAgentDirs(rootDir, "seat"); err != nil {
				t.Fatal(err)
			}
			id, err := fsq.SnapshotDeliveryRoot(rootDir)
			if err != nil {
				t.Fatal(err)
			}
			dr, err := fsq.OpenDeliveryRoot(rootDir, id)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = dr.Close() })
			binDir := t.TempDir()
			fakeBin := filepath.Join(binDir, "tool")
			if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			const nonce = "11111111-1111-4111-8111-111111111111"
			lease, err := AcquireLease(dr, nonce)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lease.Release() })
			if err := lease.LockHandles("seat"); err != nil {
				t.Fatal(err)
			}
			ticket, err := NewExecutionTicket(ExecutionTicketRequest{
				Handle:             "seat",
				LaunchNonce:        nonce,
				Mode:               AdapterModeMint,
				Provider:           ClaudeProvider,
				Backend:            tc.backend,
				Profile:            TmuxProfile().Identity(),
				ProjectRoot:        rootDir,
				SessionRoot:        rootDir,
				Cwd:                rootDir,
				ProviderExecutable: fakeBin,
				AMQExecutable:      fakeBin,
				TargetArgv:         []string{fakeBin},
				State:              ExecutionAcknowledged,
				Reason:             "running",
			})
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(&ticket)
			if err := WriteExecutionTicket(dr, lease, ticket); err != nil {
				t.Fatal(err)
			}
			got, err := LiveSeatHolder(dr, "seat")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("LiveSeatHolder = %+v, want error", got)
				}
				return
			}
			if err != nil || got != live {
				t.Fatalf("LiveSeatHolder = %+v, %v; want %+v", got, err, live)
			}
		})
	}
}
