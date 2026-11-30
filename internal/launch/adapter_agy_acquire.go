package launch

import (
	"context"

	"github.com/avivsinai/agent-message-queue/internal/agyidentity"
)

// The interactive terminal owns its own stdin and lifetime. Identity is
// acquired only through the bounded headless provider handshake.
func acquireAgyConversation(ticket ExecutionTicket) (CaptureEvidence, error) {
	ctx, cancel := context.WithTimeout(context.Background(), AgyInitEvidenceTimeout)
	defer cancel()
	event, err := agyidentity.Acquire(ctx, ticket.ProviderExecutable, ticket.Cwd)
	if err != nil {
		return CaptureEvidence{}, err
	}
	return newAgyInitEvidence(event, ticket.LaunchNonce, ticket.Handle, ticket.ProviderVersion)
}
