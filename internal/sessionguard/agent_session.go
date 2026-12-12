package sessionguard

import (
	"os"
	"strings"
)

// InAgentSession reports whether the current process carries a supported
// harness session marker. This is a confused-agent guard, not a defense
// against a process that can edit its environment or queue files.
const (
	ClaudeEnv            = "CLAUDECODE"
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
	return markedAgentEnvironment(os.Getenv)
}

// InAgentEnvironment runs the same guard on an explicit child environment.
// Nil means the child inherits the current process environment.
func InAgentEnvironment(environment []string) bool {
	if environment == nil {
		return InAgentSession()
	}
	return markedAgentEnvironment(func(name string) string {
		prefix := name + "="
		for i := len(environment) - 1; i >= 0; i-- {
			if strings.HasPrefix(environment[i], prefix) {
				return strings.TrimPrefix(environment[i], prefix)
			}
		}
		return ""
	})
}

func markedAgentEnvironment(getenv func(string) string) bool {
	for _, name := range []string{ClaudeEnv, ClaudeSessionEnv, ClaudeHostSessionEnv, CodexThreadEnv, PiSessionEnv, ManagedSessionEnv} {
		if strings.TrimSpace(getenv(name)) != "" {
			return true
		}
	}
	return false
}
