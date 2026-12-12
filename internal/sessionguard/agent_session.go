package sessionguard

import (
	"os"
	"strings"
)

// InAgentSession reports whether the current process carries a supported
// harness session marker. This is a confused-agent guard, not a defense
// against a process that can edit its environment or queue files.
const (
	ClaudeSessionEnv      = "CLAUDE_CODE_SESSION_ID"
	ClaudeHostSessionEnv  = "CLAUDE_CODE_HOST_SESSION_ID"
	ClaudeEnv             = "CLAUDECODE"
	ClaudeChildSessionEnv = "CLAUDE_CODE_CHILD_SESSION"
	AIAgentEnv            = "AI_AGENT"
	CodexThreadEnv        = "CODEX_THREAD_ID"
	// PiSessionEnv marks a managed Pi seat with its exact native session ID.
	// Launch sets it after validating the committed environment; user config
	// cannot declare or spoof it through an adapter overlay.
	PiSessionEnv = "AMQ_PI_SESSION_ID"
	// ManagedSessionEnv marks every managed co-op seat, independent of harness.
	ManagedSessionEnv = "AMQ_MANAGED_SESSION"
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

// AgentSessionMarkers returns a fresh list of every supported harness marker.
// Callers that scrub child environments use the same list as detection.
func AgentSessionMarkers() []string {
	return []string{ClaudeSessionEnv, ClaudeHostSessionEnv, ClaudeEnv, ClaudeChildSessionEnv, AIAgentEnv, CodexThreadEnv, PiSessionEnv, ManagedSessionEnv}
}

func markedAgentEnvironment(getenv func(string) string) bool {
	for _, name := range AgentSessionMarkers() {
		if strings.TrimSpace(getenv(name)) != "" {
			return true
		}
	}
	return false
}
