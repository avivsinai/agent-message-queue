package machineagent

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

// TestMain runs the package in a home of its own: every turn reads
// ~/.amq/acp.settings, the hook check reads the Claude settings under the
// home, and a binding store with no path of its own is below ~/.amq. No
// test may read or write the developer's.
func TestMain(m *testing.M) {
	testenv.RunWithPrivateHome(m)
}
