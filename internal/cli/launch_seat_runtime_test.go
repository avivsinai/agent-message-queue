//go:build darwin || linux

package cli

import (
	"os"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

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
	if wake, err := checkManagedSeatRuntime(ticket, launch.SeatLiveNeighbor); err != nil || wake == "" {
		t.Fatalf("live neighbor: wake %q, %v", wake, err)
	}
	ticket.TmuxPane.Exec.PID++
	if _, err := checkManagedSeatRuntime(ticket, launch.SeatLiveNeighbor); err == nil {
		t.Fatal("accepted a wake owned by a different exec")
	}
}
