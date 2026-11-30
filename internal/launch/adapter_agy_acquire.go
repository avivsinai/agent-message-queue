package launch

import (
	"context"
	"errors"
	"io"

	"github.com/avivsinai/agent-message-queue/internal/agyidentity"
)

// The interactive terminal owns its own stdin and lifetime. Identity is
// acquired only through the bounded headless provider handshake.
func acquireAgyConversation(ticket ExecutionTicket, terminalStderr io.Writer) (CaptureEvidence, error) {
	ctx, cancel := context.WithTimeout(context.Background(), AgyInitEvidenceTimeout)
	defer cancel()
	event, err := agyidentity.Acquire(ctx, ticket.ProviderExecutable, ticket.Cwd, terminalStderr)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return CaptureEvidence{}, agyidentity.AcquisitionDeadlineError(AgyInitEvidenceTimeout, agyidentity.WaitingForConversation(err))
		}
		return CaptureEvidence{}, err
	}
	return newAgyInitEvidence(event, ticket.LaunchNonce, ticket.Handle, ticket.ProviderVersion)
}
