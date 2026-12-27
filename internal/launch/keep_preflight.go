package launch

import (
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

// replacementConversation returns the record for the replacement ticket. A
// resume retains its validated record: historical evidence belongs to the
// saved conversation, not this new execution, so no staging write is needed.
func replacementConversation(req SeatReplaceRequest, providerVersion, seatNonce string) (ConversationRecord, error) {
	if req.KeepConversation {
		record, err := LoadConversation(req.Root, req.Handle)
		if err != nil {
			return ConversationRecord{}, err
		}
		if record.State != CaptureReady || record.PiSession != nil {
			return ConversationRecord{}, fmt.Errorf("saved conversation is not capture-ready")
		}
		return record, nil
	}
	return ConversationRecord{
		Version: ConversationVersion, Handle: req.Handle,
		State: CapturePending, ProviderVersion: providerVersion, LaunchNonce: seatNonce,
	}, nil
}

func writeReplacementConversation(req SeatReplaceRequest, lease *Lease, record ConversationRecord) error {
	if req.KeepConversation {
		return nil
	}
	return WriteConversation(req.Root, lease, record)
}

func validateKeepConversationPreflight(req *SeatReplaceRequest, ticket ExecutionTicket, target plannedAgent) error {
	if !req.KeepConversation {
		return nil
	}
	if ticket.Handle != req.Handle {
		return fmt.Errorf("keep_conversation_requires_model_only: previous execution ticket does not match replacement target")
	}
	record, err := LoadConversation(req.Root, req.Handle)
	if err != nil {
		return fmt.Errorf("keep_conversation_requires_model_only: load saved conversation: %w", err)
	}
	postSpawnCapture := ticket.Mode == AdapterModeCapture && !ticket.PreSpawnAcquire
	identityMatches := ticket.ConversationID != "" && record.Identity.ID == ticket.ConversationID ||
		postSpawnCapture && ticket.ConversationID == "" && record.LaunchNonce == ticket.LaunchNonce
	if record.State != CaptureReady || record.PiSession != nil || record.Identity.Provider != ticket.Provider ||
		record.Identity.ID == "" || !identityMatches || ticket.State != ExecutionAcknowledged {
		return fmt.Errorf("keep_conversation_requires_model_only: validated same-provider saved conversation and previous ticket identity are required")
	}
	previousArgs, err := committedConversationArgs(ticket)
	if err != nil {
		return fmt.Errorf("keep_conversation_requires_model_only: project previous declaration: %w", err)
	}
	current, found := findDeclaredAgent(req.Config, req.Handle)
	if !found {
		return fmt.Errorf("keep_conversation_requires_model_only: replacement target is not declared")
	}
	if current.Adapter != ticket.Provider {
		return fmt.Errorf("keep_conversation_requires_model_only: adapter is not a model-only field")
	}
	if !resumeConfirmsStart(ticket.Provider, target.plan) {
		return fmt.Errorf("a resumed %s seat cannot confirm its start; run amq launch seat replace without --keep-conversation to start a fresh conversation", ticket.Provider)
	}
	if target.plan.Cwd != ticket.Cwd {
		return fmt.Errorf("keep_conversation_requires_model_only: cwd changed")
	}
	if !reflect.DeepEqual(target.plan.Wrapper, ticket.Wrapper) {
		return fmt.Errorf("keep_conversation_requires_model_only: wrapper changed")
	}
	if ticket.Provider == PiProvider {
		if _, marked := ticket.TargetEnv[sessionguard.PiSessionEnv]; !marked && !hasPriorPiSessionSlot(ticket, target.plan.ConversationID) {
			return fmt.Errorf("previous Pi ticket has no single dynamic --session-id carrier; run amq launch seat replace without --keep-conversation to start a fresh conversation")
		}
	}
	if !keepConversationEnvironmentMatches(ticket, target.plan) {
		return fmt.Errorf("keep_conversation_requires_model_only: environment changed")
	}
	newProvider, err := providerExecutable(target.plan)
	newCanonical, _, canonicalErr := canonicalFile(newProvider)
	if err != nil || canonicalErr != nil || newCanonical != ticket.ProviderExecutable {
		return fmt.Errorf("keep_conversation_requires_model_only: executable changed")
	}
	if err := validateKeepConversationInputs(ticket, current, target.plan); err != nil {
		return fmt.Errorf("keep_conversation_requires_model_only: %w", err)
	}
	if current.ResumePolicy == ResumeDisabled {
		return fmt.Errorf("keep_conversation_requires_model_only: resume_policy is disabled")
	}
	if err := modelOnlyConversationDiff(previousArgs, current.Command[1:], ticket.Provider, req.keepConversationAllowDeclaredModel); err != nil {
		return fmt.Errorf("keep_conversation_requires_model_only: %w", err)
	}
	if target.plan.ConversationID != record.Identity.ID {
		return fmt.Errorf("new plan does not resume the validated saved identity")
	}
	foundSlot := false
	for _, dynamic := range target.plan.DynamicArgv {
		if dynamic.Kind != DynamicArgConversationID {
			continue
		}
		if foundSlot || dynamic.Index <= 0 || dynamic.Index >= len(target.plan.Argv) || target.plan.Argv[dynamic.Index] != record.Identity.ID {
			return fmt.Errorf("new plan's dynamic identity carrier does not match saved identity")
		}
		foundSlot = true
	}
	if !foundSlot {
		return fmt.Errorf("resume plan must contain a dynamic saved identity carrier")
	}
	return nil
}

// resumeConfirmsStart reports whether a seat that resumes plan can prove its
// start to a replacement. A capture seat that acquires no identity before its
// start is never acknowledged, except agy; embedded Codex proves its process.
func resumeConfirmsStart(provider string, plan AgentPlan) bool {
	return plan.AdapterMode != AdapterModeCapture || plan.PreSpawnAcquire || provider == AgyProvider || provider == CodexProvider
}

func keepConversationEnvironmentMatches(ticket ExecutionTicket, plan AgentPlan) bool {
	previous := ticket.TargetEnv
	// Pi plans from before ConversationEnv lack only the managed-seat marker.
	// Accept that one upgrade while keeping every other environment byte strict.
	if ticket.Provider == PiProvider && hasPriorPiSessionSlot(ticket, plan.ConversationID) &&
		slices.Contains(plan.ConversationEnv, sessionguard.PiSessionEnv) &&
		plan.EnvOverlay[sessionguard.PiSessionEnv] == plan.ConversationID {
		if _, marked := previous[sessionguard.PiSessionEnv]; !marked {
			upgraded := cloneEnv(previous)
			if upgraded == nil {
				upgraded = make(map[string]string, 1)
			}
			upgraded[sessionguard.PiSessionEnv] = plan.ConversationID
			previous = upgraded
		}
	}
	return maps.Equal(plan.EnvOverlay, previous)
}

func hasPriorPiSessionSlot(ticket ExecutionTicket, conversationID string) bool {
	if conversationID == "" || ticket.ConversationID != conversationID {
		return false
	}
	slots := 0
	for _, dynamic := range ticket.DynamicArgv {
		if dynamic.Kind != DynamicArgConversationID {
			continue
		}
		slots++
		if dynamic.Index <= 0 || dynamic.Index >= len(ticket.TargetArgv) ||
			ticket.TargetArgv[dynamic.Index-1] != "--session-id" || ticket.TargetArgv[dynamic.Index] != conversationID {
			return false
		}
	}
	return slots == 1
}

func validateKeepConversationInputs(ticket ExecutionTicket, current ProjectAgentConfig, plan AgentPlan) error {
	if ticket.DeclaredInputs != nil {
		if !sameDeclaredInput(ticket.DeclaredInputs.Initial, current.InitialInput) ||
			!sameDeclaredInput(ticket.DeclaredInputs.Resume, current.ResumeInput) {
			return fmt.Errorf("prompt/initial_input changed")
		}
		return nil
	}
	// Legacy tickets without declared_inputs remain readable for ordinary
	// operations, but cannot prove equality of both supported prompt fields
	// (including absence), so --keep-conversation refuses them.
	if supportsResumeInput(ticket.Provider) {
		return fmt.Errorf("prior execution ticket lacks declared_inputs evidence; cannot verify unchanged prompt/initial_input")
	}
	if ticket.Provider == GrokProvider {
		if ticketUsedResumeInput(ticket) {
			return fmt.Errorf("prior execution ticket lacks declared_inputs evidence; cannot verify unchanged prompt/initial_input")
		}
		if !sameConversationInput(ticket.InitialInput, current.InitialInput) || current.ResumeInput != nil {
			return fmt.Errorf("prompt/initial_input changed")
		}
		return nil
	}
	if ticket.InitialInput != nil || current.InitialInput != nil || current.ResumeInput != nil || plan.InitialInput != nil {
		return fmt.Errorf("prompt/initial_input changed")
	}
	return nil
}

func sameDeclaredInput(old *DeclaredInputDigest, new *InitialInputRequest) bool {
	return old == nil && new == nil || old != nil && new != nil && old.Kind == new.Kind && old.SHA256 == new.SHA256
}

func sameConversationInput(old *PlannedInitialInput, new *InitialInputRequest) bool {
	return old == nil && new == nil || old != nil && new != nil && old.Kind == new.Kind && old.SHA256 == new.SHA256
}

func ticketUsedResumeInput(ticket ExecutionTicket) bool {
	switch ticket.Provider {
	case ClaudeProvider, GrokProvider:
		for _, dynamic := range ticket.DynamicArgv {
			if dynamic.Kind == DynamicArgConversationID && dynamic.Index > 0 && dynamic.Index < len(ticket.TargetArgv) {
				return ticket.TargetArgv[dynamic.Index-1] == "--resume"
			}
		}
		return false
	case CodexProvider:
		if ticket.PreSpawnAcquire {
			return CodexDaemonResume(ticket)
		}
		prefix := terminalExecutionPrefix(ticket.TargetArgv, ticket.Wrapper)
		return prefix+1 < len(ticket.TargetArgv) && ticket.TargetArgv[prefix+1] == "resume"
	default:
		return false
	}
}
