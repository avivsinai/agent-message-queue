package cli

import (
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// checkExternalWake informs, without a warning, about declared external handles
// that have no wake and no running joined chat. A session root is judged alone;
// the base queue counts a wake or chat of any of its sessions.
func checkExternalWake(root, baseRoot string) (doctorCheck, bool) {
	if root == "" {
		return doctorCheck{}, false
	}
	base, session, roots := root, "", []string{root}
	if parent := opsDeclarationBase(root, baseRoot); parent != "" && classifyRoot(root) != "" {
		base, session = parent, sessionName(root)
	} else {
		sessions, err := thread.SessionRoots(base)
		if err != nil {
			return doctorCheck{}, false
		}
		for _, s := range sessions {
			roots = append(roots, s.Root)
		}
	}
	handles := launch.ReadExternalMailboxes(base).Unwoken(func(handle string) bool {
		return slices.ContainsFunc(roots, func(root string) bool { return externalHandleWoken(root, handle) })
	})
	if len(handles) == 0 {
		return doctorCheck{}, false
	}
	return doctorCheck{
		Name:    "External participant",
		Status:  "ok",
		Message: strings.Join(handles, ", ") + ": no wake and no joined chat. " + launch.ClaudeJoinAdvice(session, handles...),
	}, true
}

// externalHandleWoken is also true when the evidence cannot be read, so doctor
// gives no advice on a guess.
func externalHandleWoken(root, handle string) bool {
	wake := inspectWakeLock(root, handle)
	if wake.Exists && wake.Status == wakeLockValid && !wakeLockStaleFromProcessExamination(wake) {
		return true
	}
	switch inspectWakePiBridgeLiveness(root, handle, time.Now()).State {
	case piBridgeLivenessLive, piBridgeLivenessNotReady:
		return true
	}
	rootID, err := resolveTreeIdentityToken(root)
	if err != nil {
		return true
	}
	claude, claudeErr := harnessidentity.ClaudeHolders(rootID, handle)
	codex, codexErr := harnessidentity.CodexHolders(rootID, handle)
	if claudeErr != nil || codexErr != nil {
		return true
	}
	running, err := sessionRemoveJoinRuns(claude, codex)
	return err != nil || running != ""
}
