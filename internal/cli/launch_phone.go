package cli

import (
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/mailboxsetup"
)

const phoneLinkLinked = mailboxsetup.StateLinked

// phoneLinkResult is CLI reporting, never launch journal state.
type phoneLinkResult struct {
	State  string `json:"state"`
	Name   string `json:"name,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// linkLaunchPhone shares live seats through an already configured machine
// agent. Linking is reporting only: a failure never changes Reconcile's exit.
func linkLaunchPhone(result *launch.ReconcileResult, root *fsq.DeliveryRoot, cfg launch.ProjectConfig) map[string]*phoneLinkResult {
	if result == nil || root == nil || result.Plan == nil || !phoneLaunchOutcome(result.Outcome) {
		return nil
	}
	plans := make(map[string]launch.AgentPlan, len(result.Plan.Agents))
	for _, plan := range result.Plan.Agents {
		plans[plan.Handle] = plan
	}
	adapters := make(map[string]string, len(cfg.Agents))
	for _, agent := range cfg.Agents {
		provider, _ := launch.ManagedProvider(agent.Adapter)
		adapters[agent.Handle] = launch.HarnessForProvider(provider)
	}
	seats := make([]mailboxsetup.Seat, 0, len(result.Agents))
	for _, agent := range result.Agents {
		if !phoneLiveAgent(agent) {
			continue
		}
		plan, ok := plans[agent.Handle]
		if !ok {
			continue
		}
		conversationID := ""
		if record, err := launch.LoadConversation(root, agent.Handle); err == nil {
			conversationID = record.Identity.ID
		}
		seat := mailboxsetup.NewSeat(agent.Handle, adapters[agent.Handle], conversationID, plan.Cwd, plan.EnvOverlay)
		seat.ReplaceExisting = conversationID == "" && (agent.ConversationDisposition == launch.DispositionFresh || agent.ConversationDisposition == launch.DispositionFreshAfterStale || agent.ConversationDisposition == launch.DispositionDisabled)
		seats = append(seats, seat)
	}
	linked := mailboxsetup.Link(root, seats)
	var out map[string]*phoneLinkResult
	for _, seat := range seats {
		link, ok := linked[seat.Handle]
		if !ok {
			continue
		}
		if out == nil {
			out = make(map[string]*phoneLinkResult)
		}
		out[seat.Handle] = &phoneLinkResult{State: link.State, Name: link.Name, Reason: sanitizeForTTY(link.Reason)}
	}
	return out
}

func phoneLaunchOutcome(outcome launch.Outcome) bool {
	return outcome == launch.OutcomeCreated || outcome == launch.OutcomeAttached || outcome == launch.OutcomeRecovered
}

func phoneLiveAgent(agent launch.AgentReconcileResult) bool {
	if agent.Code != ExitSuccess {
		return false
	}
	switch agent.ConversationDisposition {
	case launch.DispositionUnchanged, launch.DispositionResumed, launch.DispositionFresh, launch.DispositionFreshAfterStale, launch.DispositionDisabled:
		return true
	default:
		return false
	}
}
