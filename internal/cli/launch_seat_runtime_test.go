//go:build darwin || linux

package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// A runtime check must find a live coop-exec record written through a
// symlinked session root, whether the seat is read through the real root or
// through the caller's symlink.
func TestCheckSeatRuntimeSymlinkedSessionRoot(t *testing.T) {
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
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	startUnix, err := launch.ProcessStartUnix(holder)
	if err != nil {
		t.Fatal(err)
	}
	if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
		Harness: launch.CodexProvider, Holder: holder, StartUnix: startUnix,
		Root: root, BaseRoot: base, Session: "collab", Me: "coder", RootID: rootID, BaseRootID: baseID,
	}); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
		Handle: "coder", LaunchNonce: "11111111-1111-4111-8111-111111111111",
		Mode: launch.AdapterModeMint, Provider: launch.CodexProvider, Backend: launch.LauncherTMux, Profile: launch.TmuxProfile().Identity(),
		ProjectRoot: canonicalBase, SessionRoot: canonicalRoot, Cwd: canonicalBase,
		ProviderExecutable: executable, AMQExecutable: executable, TargetArgv: []string{executable},
		State: launch.ExecutionAcknowledged, Reason: "acknowledged",
		Execution: &launch.PrepareExecutionOptions{WakeMode: "disabled"},
	})
	if err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, deliveryRootBase string) {
		t.Helper()
		wake, err := checkSeatRuntime(ticket, launch.SeatLiveNeighbor, false, deliveryRootBase)
		if err != nil || wake != "disabled" {
			t.Fatalf("checkSeatRuntime = %q, %v; want disabled wake", wake, err)
		}
	}
	t.Run("read through the real root", func(t *testing.T) { check(t, canonicalRoot) })
	// The caller's own spelling is read before every marker of the store, so
	// a damaged marker of another seat does not hide this live seat.
	t.Run("read through the caller's symlink beside a damaged marker", func(t *testing.T) {
		damaged := filepath.Join(os.Getenv("HOME"), ".amq", "exec-records", "current", "00000000000000000000000000000000.json")
		if err := os.WriteFile(damaged, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		check(t, root)
	})
}

// A live Codex neighbor blocked recovery of a dead Pi seat because it
// could not report a new session ID, even though its own exec never changed.
func TestRetainedCodexNeighborKeepsItsBoundWake(t *testing.T) {
	root := secureTempDirForTest(t)
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	lock := validWakeResumeLockForTest()
	lock.Root = canonicalWakeRoot(root)
	lock.PID, lock.ProcessStart, lock.BootID = holder.PID, holder.ProcessStart, holder.BootID
	lock.ResumeOwner.PID, lock.ResumeOwner.ProcessStart, lock.ResumeOwner.BootID = holder.PID, holder.ProcessStart, holder.BootID
	lock.ControlSocket = wakeControlSocketPath(lock.Root, lock.Agent, lock.Generation)
	writeWakeLockForTest(t, root, lock.Agent, lock)
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: true, StartToken: lock.ProcessStart, BootID: lock.BootID, Executable: lock.ImagePath, Args: []string{"amq", "wake", "--root", root, "--me", lock.Agent}}
	})
	ticket := launch.ExecutionTicket{SessionRoot: root, Handle: lock.Agent, Provider: launch.CodexProvider, TmuxPane: &launch.TmuxSeatProcess{Exec: holder}}
	if wake, err := checkManagedSeatRuntime(ticket, launch.SeatLiveNeighbor, root); err != nil || wake == "" {
		t.Fatalf("live neighbor: wake %q, %v", wake, err)
	}
	ticket.TmuxPane.Exec.PID++
	if _, err := checkManagedSeatRuntime(ticket, launch.SeatLiveNeighbor, root); err == nil {
		t.Fatal("accepted a wake owned by a different exec")
	}
}

// Regression (agent-message-queue-ro4j): the refusal of a seat replacement
// named a wake check without the session root, so in the project folder it read
// the base mailbox and reported the leftover lock as missing. The check also
// names a new wake, and with a live wake the replacement refused again.
func TestSeatRefusalNamesSessionRootInWakeCheck(t *testing.T) {
	root := filepath.Join(secureTempDirForTest(t), "o'brien team")
	if err := fsq.EnsureAgentDirs(root, "coder"); err != nil {
		t.Fatal(err)
	}
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	lock := validWakeResumeLockForTest()
	lock.Agent, lock.Root = "coder", canonicalWakeRoot(root)
	writeWakeLockForTest(t, root, lock.Agent, lock)
	ticket := launch.ExecutionTicket{SessionRoot: root, Handle: lock.Agent, TmuxPane: &launch.TmuxSeatProcess{Exec: holder}}
	want := "wake owner does not match the recorded exec; inspect amq wake check --root " + shellQuoteArg(root) + " --me coder"
	for state, advice := range map[launch.SeatRuntimeState]string{
		launch.SeatExited:       " (when it names a stale lock, do only its step that removes the lock, start no wake, then run the refused command again)",
		launch.SeatLiveNeighbor: "", // needs a wake of its own
	} {
		if _, err := checkFreshSeatRuntime(ticket, state, root); err == nil || err.Error() != want+advice {
			t.Fatalf("state %d refusal = %v, want %q", state, err, want+advice)
		}
	}
}
