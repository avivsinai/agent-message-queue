//go:build !darwin && !linux

package cli

import (
	"errors"

	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func sessionRemoveWakeHolder(inspection wakeLockInspection) (launch.HolderIdentity, bool, error) {
	if inspection.Exists && (wakeLockHasOwnerMarkers(inspection) || inspection.Lock.ResumeOwner != nil) {
		return launch.HolderIdentity{}, false, errors.New("owner-bound wake inspection is unsupported on this platform")
	}
	return launch.HolderIdentity{}, false, nil
}

// sessionRemoveJoinRuns cannot tell whether a joined session runs on this
// platform, so a join record leaves its seat unverified.
func sessionRemoveJoinRuns(claude []harnessidentity.ClaudeRecord, codex []harnessidentity.CodexRecord) (string, error) {
	if len(claude)+len(codex) != 0 {
		return "", errors.New("joined session inspection is unsupported on this platform")
	}
	return "", nil
}
