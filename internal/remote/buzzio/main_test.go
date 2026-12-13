package buzzio

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

// TestMain keeps the Claude settings file under the temp home each test
// passes: CLAUDE_CONFIG_DIR would move it to the developer's real one.
func TestMain(m *testing.M) {
	testenv.RunWithPrivateHome(m)
}
