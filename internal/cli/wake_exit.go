package cli

import (
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const wakeControlExitOperation = "exit"

const (
	wakeExitReady   = "ready"
	wakeExitRefused = "refused"
)

// wakeControlExitRequest asks the wake that owns the seat's terminal to prove
// whether the provider's own exit command is safe. This request is read-only.
type wakeControlExitRequest struct {
	Operation                  string                `json:"operation"`
	Generation                 string                `json:"generation"`
	Seat                       launch.HolderIdentity `json:"seat"`
	Provider                   string                `json:"provider"`
	ProviderExecutable         string                `json:"provider_executable"`
	ProviderExecutableIdentity string                `json:"provider_executable_identity"`
	ProviderArgv0              string                `json:"provider_argv0"`
	SessionID                  string                `json:"session_id"`
	NotAfter                   time.Time             `json:"not_after"`
}

type wakeControlExitResponse struct {
	Generation string `json:"generation"`
	Outcome    string `json:"outcome"`
	Reason     string `json:"reason,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

func newWakeExitRefusal(request wakeControlExitRequest, reason, detail string) wakeControlExitResponse {
	return wakeControlExitResponse{Generation: request.Generation, Outcome: wakeExitRefused, Reason: reason, Detail: detail}
}
