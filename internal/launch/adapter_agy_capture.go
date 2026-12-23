package launch

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
)

const AgyStreamInitV1 CaptureEvidenceSource = "agy_stream_init_v1"

// AgyInitEvidenceTimeout bounds a headless start that names a new
// conversation. Cancellation also stops the child process.
const AgyInitEvidenceTimeout = 15 * time.Second

type agyStreamInitPayload struct {
	Source          CaptureEvidenceSource `json:"source"`
	Provider        string                `json:"provider"`
	ProviderVersion string                `json:"provider_version"`
	LaunchNonce     string                `json:"launch_nonce"`
	Handle          string                `json:"handle"`
	ConversationID  string                `json:"conversation_id"`
	Init            []byte                `json:"init"`
}

func newAgyInitEvidence(event harnessidentity.AgyEvent, launchNonce, handle, providerVersion string) (CaptureEvidence, error) {
	if err := fsq.ValidateHandle(handle); err != nil {
		return CaptureEvidence{}, fmt.Errorf("invalid capture handle: %w", err)
	}
	if !validUUID(launchNonce) || !releaseAtLeast(providerVersion, AgyInitVerifiedVersion) || !validUUID(event.ConversationID) {
		return CaptureEvidence{}, fmt.Errorf("agy identity binding is invalid")
	}
	payload, err := json.Marshal(agyStreamInitPayload{
		Source: AgyStreamInitV1, Provider: AgyProvider, ProviderVersion: providerVersion,
		LaunchNonce: launchNonce, Handle: handle, ConversationID: event.ConversationID, Init: event.Raw,
	})
	if err != nil {
		return CaptureEvidence{}, fmt.Errorf("encode agy init evidence: %w", err)
	}
	return CaptureEvidence{
		source: AgyStreamInitV1, provider: AgyProvider, providerVersion: providerVersion,
		launchNonce: launchNonce, handle: handle, conversationID: event.ConversationID,
		verified: true, observedAt: time.Now().UTC(), payload: payload,
	}, nil
}

func validAgyCaptureEvidence(request CaptureRequest, evidence CaptureEvidence) error {
	switch {
	case !evidence.verified:
		return fmt.Errorf("evidence_unverified")
	case evidence.source != AgyStreamInitV1:
		return fmt.Errorf("evidence_source_unsupported")
	case evidence.provider != AgyProvider:
		return fmt.Errorf("provider_mismatch")
	case evidence.providerVersion != request.ExpectedProviderVersion:
		return fmt.Errorf("provider_version_mismatch")
	case evidence.launchNonce != request.LaunchNonce:
		return fmt.Errorf("launch_nonce_mismatch")
	}
	payload, err := decodeAgyStreamInitPayload(evidence.payload)
	if err != nil || evidence.handle != payload.Handle || evidence.conversationID != payload.ConversationID {
		return fmt.Errorf("invalid_conversation_identity")
	}
	return nil
}

func captureAgyIdentity(request CaptureRequest) CaptureResult {
	if !validUUID(request.LaunchNonce) {
		return degradedCapture(CaptureStale, CaptureReasonLaunchNonceMismatch)
	}
	if request.ExpectedProviderVersion == "" {
		return CaptureResult{State: CaptureUnsupported, Reason: CaptureReasonProviderVersion}
	}
	if len(request.Evidence) == 0 {
		if !request.Final {
			return CaptureResult{State: CapturePending}
		}
		return degradedCapture(CaptureStale, CaptureReasonEvidenceMissing)
	}
	identities := map[string]struct{}{}
	for _, evidence := range request.Evidence {
		if err := validAgyCaptureEvidence(request, evidence); err != nil {
			return degradedCapture(CaptureStale, CaptureReasonInvalidIdentity)
		}
		identities[evidence.conversationID] = struct{}{}
	}
	if len(identities) != 1 {
		return degradedCapture(CaptureStale, CaptureReasonEvidenceAmbiguous)
	}
	for id := range identities {
		return CaptureResult{State: CaptureReady, Identity: ConversationIdentity{Provider: AgyProvider, ID: id}}
	}
	return degradedCapture(CaptureStale, CaptureReasonEvidenceMissing)
}
