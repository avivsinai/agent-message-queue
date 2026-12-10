package sessionguard

import (
	"os"
	"strings"
)

// InAgentSession reports whether the current process carries a supported
// harness session marker. This is a confused-agent guard, not a defense
// against a process that can edit its environment or queue files.
const (
	ClaudeSessionEnv     = "CLAUDE_CODE_SESSION_ID"
	ClaudeHostSessionEnv = "CLAUDE_CODE_HOST_SESSION_ID"
	CodexThreadEnv       = "CODEX_THREAD_ID"
	// ManagedSessionEnv marks every managed co-op seat, independent of harness.
	ManagedSessionEnv = "AMQ_MANAGED_SESSION"
	// PiSessionEnv marks a managed Pi seat with its exact native session ID.
	// Launch sets it after validating the committed environment; user config
	// cannot declare or spoof it through an adapter overlay.
	PiSessionEnv = "AMQ_PI_SESSION_ID"
)

func InAgentSession() bool {
	for _, name := range []string{ClaudeSessionEnv, ClaudeHostSessionEnv, CodexThreadEnv, PiSessionEnv, ManagedSessionEnv} {
		if strings.TrimSpace(os.Getenv(name)) != "" {
			return true
		}
	}
	return false
}
