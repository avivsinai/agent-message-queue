//go:build darwin || linux

package cli

import (
	"errors"
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/wakelock"
)

func sessionRemoveWakeHolder(inspection wakeLockInspection) (launch.HolderIdentity, bool, error) {
	if !inspection.Exists {
		return launch.HolderIdentity{}, false, nil
	}
	owner := inspection.Lock.Owner
	if owner == nil && inspection.Lock.ResumeSchema == wakelock.ResumeSchemaV2 {
		owner = inspection.Lock.ResumeOwner
	}
	if owner == nil {
		if wakeLockHasOwnerMarkers(inspection) {
			return launch.HolderIdentity{}, false, errors.New("owner-bound wake has no process owner")
		}
		return launch.HolderIdentity{}, false, nil
	}
	if inspection.Lock.Owner != nil && classifyPersistedWakeClaim(inspection) != wakeClaimAuthoritative {
		return launch.HolderIdentity{}, false, errors.New("owner-bound wake is not authoritative")
	}
	if err := wakelock.ValidateAuthoritativeOwner(*owner); err != nil {
		return launch.HolderIdentity{}, false, err
	}
	return launch.LocalHolder(owner.PID, owner.ProcessStart, owner.BootID), true, nil
}

// sessionRemoveJoinRuns names the evidence of a joined Claude session or Codex
// thread that still runs, or returns "" when none does.
func sessionRemoveJoinRuns(claude []harnessidentity.ClaudeRecord, codex []harnessidentity.CodexRecord) (string, error) {
	if slices.ContainsFunc(claude, claudeSessionRuns) {
		return "claude_join", nil
	}
	if slices.ContainsFunc(codex, codexThreadRuns) {
		return "codex_join", nil
	}
	return "", nil
}
