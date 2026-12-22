package zapgate

import "github.com/avivsinai/agent-message-queue/internal/zapfence"

func init() {
	zapfence.Register()
}
