package launch

import (
	"fmt"
	"reflect"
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
	if record.State != CaptureReady || record.PiSession != nil || record.Identity.Provider != ticket.Provider ||
		record.Identity.ID == "" || record.Identity.ID != ticket.ConversationID || ticket.State != ExecutionAcknowledged {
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
	if target.plan.Cwd != ticket.Cwd || !reflect.DeepEqual(target.plan.Wrapper, ticket.Wrapper) {
		return fmt.Errorf("keep_conversation_requires_model_only: cwd/wrapper are not model-only fields")
	}
	if !reflect.DeepEqual(target.plan.InitialInput, ticket.InitialInput) {
		return fmt.Errorf("keep_conversation_requires_model_only: prompt is not a model-only field")
	}
	if current.ResumePolicy != ResumeEnabled {
		return fmt.Errorf("keep_conversation_requires_model_only: resume_policy must be enabled")
	}
	if err := modelOnlyConversationDiff(previousArgs, current.Command[1:], ticket.Provider); err != nil {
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
