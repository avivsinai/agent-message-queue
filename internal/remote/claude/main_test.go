package claude

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

// TestMain runs the package in a home of its own: the settings writer
// takes its locks and records the owner's opt-in under ~/.amq, and
// CLAUDE_CONFIG_DIR would move the settings file to the developer's real
// one.
func TestMain(m *testing.M) {
	testenv.RunWithPrivateHome(m)
}
