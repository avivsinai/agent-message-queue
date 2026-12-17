package cli

import (
	"fmt"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func validateSeatAddLiveLayout(root *fsq.DeliveryRoot, binding launch.BindingRecord) error {
	backend := launchBackends()[binding.Backend]
	if backend == nil {
		return ActionRequiredError("coder add requires a live %s layout; run amq launch first", binding.Backend)
	}
	inspection, err := backend.Inspect(launch.InspectRequest{Binding: binding, Root: root})
	if err != nil || inspection.Status != launch.InspectPresent {
		return ActionRequiredError("coder add requires a live layout (inspect=%s, error=%v); run amq launch first", inspection.Status, err)
	}
	return nil
}

func validateSeatAddPrepare(plan launch.SeatAddPlan, binding launch.BindingRecord, prepared launchapi.PrepareResultV1) error {
	observations := make(map[string]launchapi.ParticipantObservationV1, len(prepared.Observations))
	for _, observation := range prepared.Observations {
		observations[observation.Handle] = observation
	}
	bound := map[string]string{}
	for _, resource := range binding.Resources.Resources {
		bound[resource.Agent] = resource.OpaqueID
	}
	for _, agent := range plan.Config.Agents {
		observation, ok := observations[agent.Handle]
		if !ok {
			return fmt.Errorf("coder add Prepare has no observation for %s", agent.Handle)
		}
		expectedResource := "none"
		if resource := bound[agent.Handle]; resource != "" {
			expectedResource = resource
		} else if agent.Handle != plan.Agent.Handle {
			return fmt.Errorf("coder add Prepare leaves sibling %s without a binding", agent.Handle)
		}
		if observation.Resource != expectedResource || observation.ReasonCode != "" {
			return fmt.Errorf("coder add Prepare observation for %s is resource %q reason %q, want resource %q and no refusal", agent.Handle, observation.Resource, observation.ReasonCode, expectedResource)
		}
	}
	return nil
}

func seatAddPrepareRequest(root *fsq.DeliveryRoot, plan launch.SeatAddPlan, binding launch.BindingRecord) launchapi.PrepareRequestV1 {
	participants := make([]launchapi.ParticipantV1, 0, len(plan.Config.Agents))
	for _, agent := range plan.Config.Agents {
		participant := launchapi.ParticipantV1{
			Handle: agent.Handle, Runnable: true,
			Executable: agent.Command[0], Args: append([]string(nil), agent.Command[1:]...),
			ResumePolicy: launchapi.ResumePolicy(agent.ResumePolicy), OnLive: launchapi.OnLiveKeep,
			Execution: &launchapi.ExecutionOptionsV1{RequireWake: true, Wake: launchapi.WakeOptionsV1{Mode: launchapi.WakeEnabled}},
		}
		if agent.Handle == plan.Agent.Handle {
			participant.ResumePolicy = launchapi.ResumePolicyFresh
		}
		if agent.Worktree != nil && agent.Worktree.Path != "" {
			participant.Worktree = &launchapi.WorktreeV1{Path: agent.Worktree.Path, Base: agent.Worktree.Base}
		} else {
			participant.Cwd = &launchapi.WorkingDirectoryV1{Kind: launchapi.WorkingDirectoryRelative, Path: "."}
		}
		participants = append(participants, participant)
	}
	return launchapi.PrepareRequestV1{
		RequestVersion: launchapi.RequestVersionV1,
		Target:         launchapi.TargetV1{ProjectRoot: plan.ProjectRoot, BaseRoot: filepath.Dir(root.Base()), SessionRoot: root.Base(), Session: plan.Config.DefaultSession},
		Launcher:       binding.Backend, AMQExecutable: launchAMQPath(), CallerContext: map[string]string{"amq_operation": "seat-add"},
		Intent: launchapi.LaunchIntentV1{IntentVersion: launchapi.IntentVersionV1, Participants: participants},
	}
}
