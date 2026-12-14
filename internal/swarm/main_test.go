package swarm

import (
	"os"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
)

// TestMain keeps the teams and tasks directories under the temp HOME each
// test sets: CLAUDE_CONFIG_DIR would move them to the developer's real one.
// It also drops an inherited AMQ session pin, which delivery checks against
// each test's temp root.
func TestMain(m *testing.M) {
	_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
	for _, name := range []string{sessionpin.EnvRoot, sessionpin.EnvBaseRoot, sessionpin.EnvSession, sessionpin.EnvRootID, sessionpin.EnvBaseRootID} {
		_ = os.Unsetenv(name)
	}
	os.Exit(m.Run())
}
