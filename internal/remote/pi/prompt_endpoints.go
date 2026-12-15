package pi

import (
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
)

// PromptEndpoint locates one exact serving endpoint and bridge generation.
type PromptEndpoint struct {
	StateDir string
	Target   string
	Instance string
}

// PromptEndpoints returns the exact endpoint a live pi bridge publishes for
// sessionID. The target, attachment generation, and native session are one
// liveness record, so a mailbox handle alone never authorizes a prompt.
func PromptEndpoints(root, sessionID, target, generation string) []PromptEndpoint {
	if !harness.ValidPiSessionID(sessionID) {
		return nil
	}
	if !filepath.IsAbs(root) {
		return nil
	}
	entries, err := os.ReadDir(filepath.Join(root, "agents"))
	if err != nil {
		return nil
	}
	now := time.Now()
	for i, entry := range entries {
		if i == maxDiscoverHandles {
			break
		}
		handle := entry.Name()
		if !entry.IsDir() || fsq.ValidateHandle(handle) != nil {
			continue
		}
		live := liveBridgeForHandle(root, handle, now)
		if !live.live || live.surface != "tui" || !live.hasUI || live.sessionID != sessionID || live.gen != generation || !validGeneration(live.gen) ||
			live.promptTarget != target || live.promptTarget != "pi:"+handle || live.promptStateDir != filepath.Join(root, "extensions", "remote") {
			continue
		}
		return []PromptEndpoint{{StateDir: live.promptStateDir, Target: live.promptTarget, Instance: live.gen}}
	}
	return nil
}
