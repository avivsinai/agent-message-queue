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
	PiSessionEnv          = "AMQ_PI_SESSION_ID"
	ManagedSessionEnv     = "AMQ_MANAGED_SESSION"
)

// AgentSessionMarkers is the single marker set used by detection and test
// cleanup. It is internal to this module; callers must treat it as read-only.
var AgentSessionMarkers = [...]string{ClaudeSessionEnv, ClaudeHostSessionEnv, ClaudeEnv, ClaudeChildSessionEnv, AIAgentEnv, CodexThreadEnv, PiSessionEnv, ManagedSessionEnv}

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
	for _, name := range AgentSessionMarkers {
		if strings.TrimSpace(getenv(name)) != "" {
			return true
		}
	}
	return false
}
