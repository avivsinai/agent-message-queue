package launch

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
)

const (
	ConversationVersion = 1
	conversationDir     = "meta/launch/conversations"
)

// PiSessionConfirmation retains what a dispatched seat requested and observed.
type PiSessionConfirmation struct {
	Requested    string    `json:"requested"`
	Reported     string    `json:"reported,omitempty"`
	DispatchedAt time.Time `json:"dispatched_at"`
}

// ConversationRecord is provider-qualified runtime state for one
// (session, handle). It carries no execution authority.
type ConversationRecord struct {
	PiSession         *PiSessionConfirmation         `json:"pi_session,omitempty"`
	Version           int                            `json:"version"`
	Handle            string                         `json:"handle"`
	State             CaptureState                   `json:"state"`
	Identity          ConversationIdentity           `json:"identity,omitempty"`
	ProviderVersion   string                         `json:"provider_version,omitempty"`
	LaunchNonce       string                         `json:"launch_nonce"`
	ExecutionEvidence *ConversationExecutionEvidence `json:"execution_evidence,omitempty"`
	EvidenceRefs      []string                       `json:"evidence_refs,omitempty"`
	Reason            CaptureReason                  `json:"reason,omitempty"`
}

// ConversationExecutionEvidence records the managed backend result that
// proves a planned agent process started. It does not grant execution
// authority; it prevents a minted identity from becoming resumable from plan
// output alone.
type ConversationExecutionEvidence struct {
	Backend        string  `json:"backend"`
	Profile        string  `json:"profile"`
	Outcome        Outcome `json:"outcome"`
	LaunchNonce    string  `json:"launch_nonce"`
	ConversationID string  `json:"conversation_id,omitempty"`
}

func (record ConversationRecord) Validate() error {
	if record.Version != ConversationVersion {
		return fmt.Errorf("unsupported conversation record version %d", record.Version)
	}
	if err := fsq.ValidateHandle(record.Handle); err != nil {
		return fmt.Errorf("invalid conversation handle: %w", err)
	}
	if !validUUID(record.LaunchNonce) {
		return fmt.Errorf("conversation launch nonce must be a UUID")
	}
	if record.ExecutionEvidence != nil {
		if strings.TrimSpace(record.ExecutionEvidence.Backend) == "" || strings.TrimSpace(record.ExecutionEvidence.Profile) == "" {
			return fmt.Errorf("conversation execution evidence is incomplete")
		}
		if record.ExecutionEvidence.Outcome != OutcomeCreated {
			return fmt.Errorf("conversation execution evidence outcome must be created")
		}
		if record.ExecutionEvidence.LaunchNonce != record.LaunchNonce {
			return fmt.Errorf("conversation execution evidence launch nonce mismatch")
		}
	}
	seenEvidence := make(map[string]struct{}, len(record.EvidenceRefs))
	for i, id := range record.EvidenceRefs {
		if !validDigest(id) {
			return fmt.Errorf("conversation evidence_refs[%d] is not a canonical digest", i)
		}
		if _, exists := seenEvidence[id]; exists {
			return fmt.Errorf("duplicate conversation evidence ref %q", id)
		}
		seenEvidence[id] = struct{}{}
	}
	if proof := record.PiSession; proof != nil {
		if !validUUID(proof.Requested) || proof.DispatchedAt.IsZero() ||
			(record.State != CapturePending && record.State != CaptureStale) ||
			(proof.Reported != "" && (record.State != CaptureStale || !harness.ValidPiSessionID(proof.Reported))) {
			return fmt.Errorf("invalid Pi session confirmation")
		}
	}
	switch record.State {
	case CapturePending:
		if record.Identity.Provider != "" || record.Identity.ID != "" {
			return fmt.Errorf("pending conversation must not contain an identity")
		}
		if record.ExecutionEvidence != nil {
			return fmt.Errorf("pending conversation must not contain execution evidence")
		}
		if len(record.EvidenceRefs) != 0 {
			return fmt.Errorf("pending conversation must not contain evidence refs")
		}
	case CaptureReady:
		if strings.TrimSpace(record.Identity.Provider) == "" || !validUUID(record.Identity.ID) {
			return fmt.Errorf("ready conversation requires a provider-qualified UUID")
		}
		if record.ExecutionEvidence == nil {
			return fmt.Errorf("ready conversation requires execution evidence")
		}
		if record.ExecutionEvidence.ConversationID != record.Identity.ID {
			return fmt.Errorf("conversation execution evidence identity mismatch")
		}
	case CaptureStale, CaptureUnsupported:
		if record.Reason == "" {
			return fmt.Errorf("terminal conversation state %q requires a reason", record.State)
		}
	default:
		return fmt.Errorf("invalid conversation state %q", record.State)
	}
	return nil
}

func WriteConversation(root *fsq.DeliveryRoot, lease *Lease, record ConversationRecord) error {
	if err := lease.authorizeWrite(root); err != nil {
		return err
	}
	if !lease.holdsHandle(record.Handle) {
		return fmt.Errorf("conversation handle %q is not locked by the session lease", record.Handle)
	}
	if err := record.Validate(); err != nil {
		return err
	}
	if err := validateConversationEvidence(root, record); err != nil {
		return err
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = root.WriteFileAtomic(conversationDir, record.Handle+".json", data, 0o600)
	return err
}

// A legacy Claude ID was the nonce shared by the entire launch. Preserve a
// transcript claimed by two seats until its owner resolves their identities.
func checkLegacyClaudeConversation(root *fsq.DeliveryRoot, record ConversationRecord) error {
	if record.State != CaptureReady || record.Identity.Provider != ClaudeProvider || record.Identity.ID != record.LaunchNonce {
		return nil
	}
	entries, err := root.ReadDir(conversationDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		handle, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || handle == record.Handle {
			continue
		}
		other, err := LoadConversation(root, handle)
		if err != nil {
			return fmt.Errorf("verify legacy Claude conversation ownership: %w", err)
		}
		if other.State == CaptureReady && other.Identity == record.Identity {
			return exitcode.ActionRequiredError("Claude seats %s and %s share conversation %s; run amq launch --fresh to start new conversations", record.Handle, handle, record.Identity.ID)
		}
	}
	return nil
}

func LoadConversation(root *fsq.DeliveryRoot, handle string) (ConversationRecord, error) {
	if root == nil {
		return ConversationRecord{}, fmt.Errorf("missing pinned session root")
	}
	if err := fsq.ValidateHandle(handle); err != nil {
		return ConversationRecord{}, err
	}
	file, info, err := root.OpenRegularNoFollow(filepath.Join(conversationDir, handle+".json"))
	if err != nil {
		return ConversationRecord{}, err
	}
	defer func() { _ = file.Close() }()
	if info.Mode().Perm() != 0o600 {
		return ConversationRecord{}, fmt.Errorf("conversation record permissions are %04o, want 0600", info.Mode().Perm())
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return ConversationRecord{}, err
	}
	var record ConversationRecord
	if err := decodeStrict(data, &record); err != nil {
		return ConversationRecord{}, fmt.Errorf("decode conversation record: %w", err)
	}
	if err := record.Validate(); err != nil {
		return ConversationRecord{}, err
	}
	if err := validateConversationEvidence(root, record); err != nil {
		return ConversationRecord{}, err
	}
	if record.Handle != handle {
		return ConversationRecord{}, fmt.Errorf("conversation record handle %q does not match %q", record.Handle, handle)
	}
	return record, nil
}

func validateConversationEvidence(root *fsq.DeliveryRoot, record ConversationRecord) error {
	if len(record.EvidenceRefs) == 0 {
		return nil // Legacy ready records remain readable until their next capture.
	}
	providerCapture := false
	cursorCapture := false
	codexCapture := false
	agyCapture := false
	for _, id := range record.EvidenceRefs {
		evidence, _, err := ReadEvidence(root, id)
		if err != nil {
			return err
		}
		if evidence.Handle != record.Handle {
			return fmt.Errorf("conversation evidence handle mismatch")
		}
		if evidence.Kind == EvidenceProviderCapture {
			providerCapture = true
			switch record.Identity.Provider {
			case CursorProvider:
				payload, decodeErr := decodeCursorCreateChatPayload(evidence.Payload)
				if decodeErr != nil {
					return decodeErr
				}
				if payload.Handle != record.Handle || payload.LaunchNonce != record.LaunchNonce ||
					payload.Provider != record.Identity.Provider || payload.ProviderVersion != record.ProviderVersion ||
					payload.ConversationID != record.Identity.ID {
					return fmt.Errorf("cursor conversation evidence binding mismatch")
				}
				cursorCapture = true
			case AgyProvider:
				payload, decodeErr := decodeAgyStreamInitPayload(evidence.Payload)
				if decodeErr != nil {
					return decodeErr
				}
				if payload.Handle != record.Handle || payload.LaunchNonce != record.LaunchNonce ||
					payload.Provider != record.Identity.Provider || payload.ProviderVersion != record.ProviderVersion ||
					payload.ConversationID != record.Identity.ID {
					return fmt.Errorf("agy conversation evidence binding mismatch")
				}
				agyCapture = true
			case CodexProvider:
				if err := validateCodexConversationCapture(root, evidence.Payload, record); err != nil {
					return err
				}
				codexCapture = true
			}
		}
	}
	if record.Identity.Provider == CodexProvider && (!providerCapture || !codexCapture) {
		return fmt.Errorf("capture conversation requires provider_capture evidence")
	}
	if record.Identity.Provider == CursorProvider && !cursorCapture {
		return fmt.Errorf("cursor capture conversation requires bound provider_capture evidence")
	}
	if record.Identity.Provider == AgyProvider && (!providerCapture || !agyCapture) {
		return fmt.Errorf("agy capture conversation requires bound provider_capture evidence")
	}
	return nil
}

// ConversationCapture is the provider capture that made a conversation
// resumable. Socket is the daemon endpoint that acquired a daemon thread; its
// path is fixed by the canonical CODEX_HOME, so it names that home too.
type ConversationCapture struct {
	Source CaptureEvidenceSource
	Socket string
}

// ReadConversationCapture reads the capture that made record resumable. The
// record keeps that evidence across resumed generations. A legacy record
// without evidence has none.
func ReadConversationCapture(root *fsq.DeliveryRoot, record ConversationRecord) (ConversationCapture, error) {
	for _, id := range record.EvidenceRefs {
		evidence, _, err := ReadEvidence(root, id)
		if err != nil {
			return ConversationCapture{}, err
		}
		if evidence.Kind != EvidenceProviderCapture {
			continue
		}
		var envelope struct {
			Source CaptureEvidenceSource `json:"source"`
		}
		if err := json.Unmarshal(evidence.Payload, &envelope); err != nil {
			return ConversationCapture{}, fmt.Errorf("decode conversation capture source: %w", err)
		}
		if envelope.Source != CodexDaemonThreadV1 {
			return ConversationCapture{Source: envelope.Source}, nil
		}
		payload, err := decodeCodexDaemonPayload(evidence.Payload)
		if err != nil {
			return ConversationCapture{}, err
		}
		return ConversationCapture{Source: envelope.Source, Socket: payload.Socket}, nil
	}
	return ConversationCapture{}, nil
}

func planResume(adapter HarnessAdapter, root *fsq.DeliveryRoot, base PlanRequest, conversation ConversationRecord) (AgentPlan, error) {
	capture, err := ReadConversationCapture(root, conversation)
	if err != nil {
		return AgentPlan{}, err
	}
	return adapter.PlanResume(ResumeRequest{PlanRequest: base, Conversation: conversation.Identity, Capture: capture})
}
