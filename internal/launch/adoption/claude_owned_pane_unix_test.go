//go:build darwin || linux

package adoption

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestClaudeOwnedPaneProof(t *testing.T) {
	t.Run("matching pane and descendant", func(t *testing.T) {
		f := newClaudeFixture(t)
		pane := prepareOwnedPaneClaudeFixture(f, false)
		if err := f.owner.InspectNativeConversation(context.Background(), f.request); err != nil {
			t.Fatalf("accept AMQ-owned native process through its marked pane: %v", err)
		}
		if pane.PaneProcess != f.holder {
			t.Fatal("fixture did not retain the exact pane start identity")
		}
	})
	t.Run("unrelated native process refused", func(t *testing.T) {
		f := newClaudeFixture(t)
		prepareOwnedPaneClaudeFixture(f, true)
		requireClaudeRefusal(t, f.owner.InspectNativeConversation(context.Background(), f.request), launch.NativeAdoptionSourceUnverified)
	})
	t.Run("another launch nonce refused", func(t *testing.T) {
		f := newClaudeFixture(t)
		prepareOwnedPaneClaudeFixture(f, false)
		f.request.LaunchNonce = "72727272-7289-4aaa-aaaa-726262727282"
		requireClaudeRefusal(t, f.owner.InspectNativeConversation(context.Background(), f.request), launch.NativeAdoptionSourceUnverified)
	})
}

func TestClaudeOwnedPaneRefusesRegistryAndAnchorConflicts(t *testing.T) {
	t.Run("current owner has wrong registry kind", func(t *testing.T) {
		f := newClaudeFixture(t)
		pane := prepareOwnedPaneClaudeFixture(f, false)
		f.writeRegistry(pane.Exec.PID, "background", fixtureNativeID)
		requireClaudeRefusal(t, f.owner.InspectNativeConversation(context.Background(), f.request), launch.NativeAdoptionSourceUnverified)
	})
	t.Run("second current native owner", func(t *testing.T) {
		f := newClaudeFixture(t)
		prepareOwnedPaneClaudeFixture(f, false)
		f.registryPath = filepath.Join(f.configDir, "sessions", strconv.Itoa(f.holder.PID)+".json")
		f.writeRegistry(f.holder.PID, "interactive", fixtureNativeID)
		requireClaudeRefusal(t, f.owner.InspectNativeConversation(context.Background(), f.request), launch.NativeAdoptionSourceUnverified)
	})
	t.Run("returned pane differs from ticket", func(t *testing.T) {
		f := newClaudeFixture(t)
		prepareOwnedPaneClaudeFixture(f, false)
		inspect := f.owner.inspectPane
		f.owner.inspectPane = func(ctx context.Context, root *fsq.DeliveryRoot, current launch.ExecutionTicket) (*launch.TmuxSeatProcess, error) {
			pane, err := inspect(ctx, root, current)
			if err != nil {
				return nil, err
			}
			if pane != nil {
				other := *pane
				other.Window = "@78"
				return &other, nil
			}
			return nil, nil
		}
		requireClaudeRefusal(t, f.owner.InspectNativeConversation(context.Background(), f.request), launch.NativeAdoptionSourceUnverified)
	})
}

func prepareOwnedPaneClaudeFixture(f *claudeFixture, unrelated bool) launch.TmuxSeatProcess {
	f.t.Helper()
	if err := os.Remove(f.registryPath); err != nil {
		f.t.Fatal(err)
	}
	proof := f.loadProof()
	proof.Holder.PID = 2147483646
	f.writeProofUnder("source", proof)
	command := exec.Command("sh", "-c", "read x")
	stdin, err := command.StdinPipe()
	if err != nil {
		f.t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = stdin.Close(); _ = command.Wait() })
	child, err := launch.HolderOf(command.Process.Pid)
	if err != nil {
		f.t.Fatal(err)
	}
	paneHolder := f.holder
	nativeOwnerPID := command.Process.Pid
	if unrelated {
		paneHolder = child
		nativeOwnerPID = f.holder.PID
	}
	anchor := launch.TmuxSeatProcess{
		Session: "$77", Window: "@77", Pane: "%77", LayoutNonce: "1f8b54ee-1b0a-4af2-9fbc-49d0a2111821",
		Server: f.holder, PaneProcess: paneHolder, Exec: child,
	}
	provider := filepath.Join(f.home, "bin", launch.ClaudeProvider)
	writeClaudeFixtureBytes(f.t, provider, []byte("#!/bin/sh\nexit 0\n"))
	if err := os.Chmod(provider, 0o700); err != nil {
		f.t.Fatal(err)
	}
	amq, err := os.Executable()
	if err != nil {
		f.t.Fatal(err)
	}
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
		Handle: f.request.Handle, LaunchNonce: f.request.LaunchNonce, Mode: launch.AdapterModeMint,
		Provider: launch.ClaudeProvider, ConversationID: fixtureNativeID, Backend: launch.LauncherTMux,
		Profile: launch.TmuxProfile().Identity(), ProjectRoot: f.workspace, SessionRoot: f.rootDir, Cwd: f.workspace,
		ProviderExecutable: provider, AMQExecutable: amq,
		TargetArgv:  []string{provider, "--resume", fixtureNativeID},
		DynamicArgv: []launch.DynamicArg{{Index: 2, Kind: launch.DynamicArgConversationID}},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	ticket.TmuxPane = &anchor
	lease, err := launch.AcquireLease(f.root, f.request.LaunchNonce)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := lease.LockHandles(f.request.Handle); err != nil {
		f.t.Fatal(err)
	}
	if err := launch.WriteExecutionTicket(f.root, lease, ticket); err != nil {
		f.t.Fatal(err)
	}
	f.registryPath = filepath.Join(f.configDir, "sessions", strconv.Itoa(nativeOwnerPID)+".json")
	f.writeRegistry(nativeOwnerPID, "interactive", fixtureNativeID)
	f.owner = NewClaude().(*claudeInspector)
	f.owner.inspectPane = func(_ context.Context, _ *fsq.DeliveryRoot, current launch.ExecutionTicket) (*launch.TmuxSeatProcess, error) {
		if current.TmuxPane == nil || *current.TmuxPane != anchor {
			f.t.Fatal("inspector did not retain the exact execution anchor")
		}
		return &anchor, nil
	}
	return anchor
}
