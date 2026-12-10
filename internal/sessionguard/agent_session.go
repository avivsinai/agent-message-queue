package sessionguard

import (
	"os"
	"strings"
)

// InAgentSession reports whether the current process carries a supported
// harness session marker. This is a confused-agent guard, not a defense
// against a process that can edit its environment or queue files.
func InAgentSession() bool {
	for _, name := range []string{"CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_HOST_SESSION_ID", "CODEX_THREAD_ID"} {
		if strings.TrimSpace(os.Getenv(name)) != "" {
			return true
		}
	}
	return false
}
