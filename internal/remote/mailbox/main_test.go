package mailbox

import (
	"os"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.ClearSessionRouting()
	os.Exit(m.Run())
}
