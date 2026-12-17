//go:build darwin || linux

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestClaudeSeatStatusHostOwner(t *testing.T) {
	root := filepath.Join(t.TempDir(), "queue")
	ancestors := launch.Ancestors()
	if len(ancestors) < 2 {
		t.Skip("test needs two proven ancestors")
	}
	writeOwner := func(holder launch.HolderIdentity) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"root": root, "handle": "fixture-alpha", "holder": holder,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(envSeatHostOwner, string(raw))
	}

	t.Run("direct owner", func(t *testing.T) {
		writeOwner(ancestors[0])
		if !claudeSeatStatusHostAllowed(root, "fixture-alpha", ancestors[0].PID) {
			t.Fatal("direct owner was refused")
		}
	})
	t.Run("nested host", func(t *testing.T) {
		writeOwner(ancestors[0])
		if claudeSeatStatusHostAllowed(root, "fixture-alpha", ancestors[1].PID) {
			t.Fatal("different nested host was accepted")
		}
	})
	t.Run("no owner", func(t *testing.T) {
		t.Setenv(envSeatHostOwner, "")
		if claudeSeatStatusHostAllowed(root, "fixture-alpha", ancestors[0].PID) {
			t.Fatal("missing owner was accepted")
		}
	})
	t.Run("wrong root", func(t *testing.T) {
		raw, err := json.Marshal(seatHostOwner{Root: root + "-other", Handle: "fixture-alpha", Holder: ancestors[0]})
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(envSeatHostOwner, string(raw))
		if claudeSeatStatusHostAllowed(root, "fixture-alpha", ancestors[0].PID) {
			t.Fatal("owner for another root was accepted")
		}
	})
	t.Run("wrong handle", func(t *testing.T) {
		raw, err := json.Marshal(seatHostOwner{Root: root, Handle: "fixture-beta", Holder: ancestors[0]})
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(envSeatHostOwner, string(raw))
		if claudeSeatStatusHostAllowed(root, "fixture-alpha", ancestors[0].PID) {
			t.Fatal("owner for another handle was accepted")
		}
	})
	t.Run("forged pid beyond proven hook hops", func(t *testing.T) {
		if len(ancestors) < 3 {
			t.Skip("test needs three proven ancestors")
		}
		writeOwner(ancestors[2])
		if claudeSeatStatusHostAllowed(root, "fixture-alpha", ancestors[2].PID) {
			t.Fatal("host outside the two-hop hook proof was accepted")
		}
	})
}

func TestClaudeSeatStatusInvalidWakeLockFailsClosed(t *testing.T) {
	root := filepath.Join(t.TempDir(), "queue")
	if err := fsq.EnsureAgentDirs(root, "fixture-alpha"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "agents", "fixture-alpha", wakeLockFileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	ancestors := launch.Ancestors()
	if len(ancestors) == 0 {
		t.Skip("test needs a proven ancestor")
	}
	raw, err := json.Marshal(seatHostOwner{Root: root, Handle: "fixture-alpha", Holder: ancestors[0]})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(envSeatHostOwner, string(raw))
	if claudeSeatStatusHostAllowed(root, "fixture-alpha", ancestors[0].PID) {
		t.Fatal("invalid wake lock allowed the inherited environment to take over")
	}
}

func TestClaudeSeatStatusOwnerlessWakeLockChecksHost(t *testing.T) {
	root := filepath.Join(t.TempDir(), "queue")
	if err := fsq.EnsureAgentDirs(root, "fixture-alpha"); err != nil {
		t.Fatal(err)
	}
	ancestors := launch.Ancestors()
	if len(ancestors) < 2 {
		t.Skip("test needs two proven ancestors")
	}
	lockPID := ancestors[1].PID
	realProcess := inspectWakeProcess(lockPID)
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		if pid == lockPID {
			return wakeProcessInfo{PID: pid, Running: true, StartToken: realProcess.StartToken, BootID: realProcess.BootID, Executable: "amq", Args: []string{"amq", "wake"}}
		}
		return wakeProcessInfo{PID: pid}
	})
	writeWakeLockForTest(t, root, "fixture-alpha", wakeLock{
		PID: lockPID, Root: root, Agent: "fixture-alpha", Started: time.Now().UTC().Format(time.RFC3339),
		ProcessStart: realProcess.StartToken, BootID: realProcess.BootID, Executable: "amq", Args: []string{"amq", "wake"},
	})
	if !claudeSeatStatusHostAllowed(root, "fixture-alpha", ancestors[1].PID) {
		t.Fatal("ownerless wake lock refused its own host")
	}
	if claudeSeatStatusHostAllowed(root, "fixture-alpha", ancestors[0].PID) {
		t.Fatal("ownerless wake lock accepted a nested host")
	}
}

func TestClaudeSeatStatusWakeOwnerOverridesInheritedEnv(t *testing.T) {
	root := filepath.Join(t.TempDir(), "queue")
	if err := fsq.EnsureAgentDirs(root, "fixture-alpha"); err != nil {
		t.Fatal(err)
	}
	ancestors := launch.Ancestors()
	if len(ancestors) < 2 {
		t.Skip("test needs two proven ancestors")
	}
	realProcess := inspectWakeProcess(os.Getpid())
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		if pid == os.Getpid() {
			return wakeProcessInfo{PID: pid, Running: true, StartToken: realProcess.StartToken, BootID: realProcess.BootID, Executable: "amq", Args: []string{"amq", "wake"}}
		}
		return wakeProcessInfo{PID: pid}
	})
	owner := wakeOwner{PID: ancestors[0].PID, ProcessStart: ancestors[0].ProcessStart, BootID: ancestors[0].BootID}
	writeWakeLockForTest(t, root, "fixture-alpha", wakeLock{
		PID: os.Getpid(), Root: root, Agent: "fixture-alpha", Started: time.Now().UTC().Format(time.RFC3339),
		ProcessStart: realProcess.StartToken, BootID: realProcess.BootID, Executable: "amq", Args: []string{"amq", "wake"},
		ResumeOwner: &owner,
	})
	raw, err := json.Marshal(seatHostOwner{Root: root, Handle: "fixture-alpha", Holder: ancestors[1]})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(envSeatHostOwner, string(raw))
	if !claudeSeatStatusHostAllowed(root, "fixture-alpha", ancestors[0].PID) {
		t.Fatal("wake owner lost to an inherited environment owner")
	}
	if claudeSeatStatusHostAllowed(root, "fixture-alpha", ancestors[1].PID) {
		t.Fatal("inherited environment owner overrode the wake lock")
	}
}
