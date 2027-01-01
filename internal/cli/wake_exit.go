package cli

import (
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const wakeControlExitOperation = "exit"

const (
	wakeExitReady         = "ready"
	wakeExitTyped         = "typed"
	wakeExitSignaled      = "signaled"
	wakeExitRefused       = "refused"
	wakeExitIndeterminate = "indeterminate"
)

// wakeControlExitRequest asks the wake that owns the seat's terminal to prove
// whether the provider's own exit command is safe. Preflight is read-only.
type wakeControlExitRequest struct {
	Operation  string                `json:"operation"`
	Generation string                `json:"generation"`
	Seat       launch.HolderIdentity `json:"seat"`
	Provider   string                `json:"provider"`
	SessionID  string                `json:"session_id"`
	NotAfter   time.Time             `json:"not_after"`
	// StopSignal selects the no-dialog-hook path. The wake proves that the
	// hook is still missing before it sends one SIGTERM instead of typing /exit.
	StopSignal bool `json:"stop_signal,omitempty"`
	Preflight  bool `json:"preflight,omitempty"`
}

type wakeControlExitResponse struct {
	Generation string `json:"generation"`
	Outcome    string `json:"outcome"`
	Reason     string `json:"reason,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

// wakeExitReplyLostError marks only a sent typed request whose reply was lost.
// Close may prove the seat exit without claiming that the wake answered.
type wakeExitReplyLostError struct{ error }

type wakeExitAttempt struct {
	request        wakeControlExitRequest
	writeAttempted bool
	reason         string
}

func newWakeExitRefusal(request wakeControlExitRequest, reason, detail string) wakeControlExitResponse {
	return wakeControlExitResponse{Generation: request.Generation, Outcome: wakeExitRefused, Reason: reason, Detail: detail}
}
