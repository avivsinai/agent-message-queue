package sessionguard

import (
	"os"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/harness"
)

// InAgentSession reports whether the current process carries a supported
// harness session marker. This is a confused-agent guard, not a defense
// against a process that can edit its environment or queue files.
const (
	ClaudeSessionEnv     = "CLAUDE_CODE_SESSION_ID"
	ClaudeHostSessionEnv = "CLAUDE_CODE_HOST_SESSION_ID"
	CodexThreadEnv       = "CODEX_THREAD_ID"
)

func InAgentSession() bool {
	for _, name := range []string{ClaudeSessionEnv, ClaudeHostSessionEnv, CodexThreadEnv, harness.PiSessionEnv} {
		if strings.TrimSpace(os.Getenv(name)) != "" {
			return true
		}
	}
	return false
}
