package cli

import (
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/mailboxsetup"
)

const phoneLinkLinked = mailboxsetup.StateLinked

// linkLaunchPhone shares live seats through an already configured machine
// agent. Linking is reporting only: a failure never changes Reconcile's exit.
func linkLaunchPhone(result *launch.ReconcileResult, root *fsq.DeliveryRoot, cfg launch.ProjectConfig) {
	if result == nil || root == nil || result.Plan == nil || !phoneLaunchOutcome(result.Outcome) {
		return
	}
	plans := make(map[string]launch.AgentPlan, len(result.Plan.Agents))
	for _, plan := range result.Plan.Agents {
		plans[plan.Handle] = plan
	}
	adapters := make(map[string]string, len(cfg.Agents))
	for _, agent := range cfg.Agents {
		adapters[agent.Handle] = agent.Adapter
	}
	var eligible []int
	seats := make([]mailboxsetup.Seat, 0, len(result.Agents))
	for i, agent := range result.Agents {
		if !phoneLiveAgent(agent) {
			continue
		}
		plan, ok := plans[agent.Handle]
		if !ok {
			continue
		}
		eligible = append(eligible, i)
		seats = append(seats, mailboxsetup.NewSeat(agent.Handle, adapters[agent.Handle], plan.ConversationID, plan.Cwd, plan.EnvOverlay))
	}
	links := mailboxsetup.Link(root, seats)
	for _, i := range eligible {
		link, ok := links[result.Agents[i].Handle]
		if !ok {
			continue
		}
		result.Agents[i].PhoneLink = &launch.PhoneLinkResult{State: link.State, Name: link.Name, Reason: sanitizeForTTY(link.Reason)}
	}
}

func phoneLaunchOutcome(outcome launch.Outcome) bool {
	return outcome == launch.OutcomeCreated || outcome == launch.OutcomeAttached || outcome == launch.OutcomeRecovered
}

func phoneLiveAgent(agent launch.AgentReconcileResult) bool {
	if agent.Code != ExitSuccess {
		return false
	}
	switch agent.ConversationDisposition {
	case launch.DispositionUnchanged, launch.DispositionResumed, launch.DispositionFresh, launch.DispositionFreshAfterStale:
		return true
	default:
		return false
	}
}
