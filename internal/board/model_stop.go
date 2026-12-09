package board

import "github.com/avivsinai/agent-message-queue/internal/board/usage"

// ModelStop carries the one final assistant error and its retry class from
// the transcript through the projection to the floor notifier.
type ModelStop = usage.PiModelStop
