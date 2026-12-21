//go:build darwin || linux

package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

func codexSeatStatusFence(thread string) string {
	if thread == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("codex\x00" + thread))
	return hex.EncodeToString(sum[:16])
}

// codexSeatStatusHostAllowed binds the receiver's shell to the provider that
// ran it. The installed hook command stays unchanged; its process tree is the
// additional evidence, not a new flag or a provider-trust change.
func codexSeatStatusHostAllowed(root, me string) bool {
	host := wakeDialogHookHost(os.Getppid())
	if host == nil {
		return false
	}
	inspection := inspectWakeLock(root, me)
	if inspection.Exists {
		if inspection.Status != wakeLockValid {
			return false
		}
		if owner := inspection.Lock.ResumeOwner; owner != nil {
			expected := launch.LocalHolder(owner.PID, owner.ProcessStart, owner.BootID)
			return launch.ProcessRunsUnder(host.PID, expected)
		}
		// An ownerless lock names no Codex process to prove the shell against.
		return false
	}
	var owner seatHostOwner
	if json.Unmarshal([]byte(os.Getenv(envSeatHostOwner)), &owner) != nil || owner.Handle != me {
		return false
	}
	canonicalRoot, err := canonicalizeWakeRoot(root)
	if err != nil {
		return false
	}
	ownerRoot, err := canonicalizeWakeRoot(owner.Root)
	return err == nil && ownerRoot == canonicalRoot && launch.ProcessRunsUnder(host.PID, owner.Holder)
}

func writeCodexSeatStatus(root, me, thread, state string) error {
	if os.Getenv("AMQ_SEAT_STATUS") != "1" || !codexSeatStatusHostAllowed(root, me) {
		return nil
	}
	if info, err := os.Stat(fsq.AgentBase(root, me)); err != nil || !info.IsDir() {
		return nil
	}
	background := false
	_, err := presence.SetHookActivity(root, me, state, codexSeatStatusFence(thread), &background, state == "running")
	return err
}
