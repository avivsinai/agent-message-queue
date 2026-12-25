package sessionlog

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.RunWithPrivateHome(m)
}
