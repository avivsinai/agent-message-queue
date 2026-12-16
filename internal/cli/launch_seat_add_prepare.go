package cli

import (
	"fmt"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func validateSeatAddPrepare(plan launch.SeatAddPlan, binding launch.BindingRecord, prepared launchapi.PrepareResultV1) error {
	observations := make(map[string]launchapi.ParticipantObservationV1, len(prepared.Observations))
	for _, observation := range prepared.Observations {
		observations[observation.Handle] = observation
	}
	bound := map[string]bool{}
	for _, resource := range binding.Resources.Resources {
		bound[resource.Agent] = true
	}
	for _, agent := range plan.Config.Agents {
		observation, ok := observations[agent.Handle]
		if !ok {
			return fmt.Errorf("coder add Prepare has no observation for %s", agent.Handle)
		}
		expected := "created"
		if bound[agent.Handle] {
			expected = "kept"
		} else if agent.Handle != plan.Agent.Handle {
			return fmt.Errorf("coder add Prepare leaves sibling %s without a binding", agent.Handle)
		}
		if observation.Disposition != expected {
			return fmt.Errorf("coder add Prepare disposition for %s is %s, want %s", agent.Handle, observation.Disposition, expected)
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
		Target:   launchapi.TargetV1{ProjectRoot: plan.ProjectRoot, BaseRoot: filepath.Dir(root.Base()), SessionRoot: root.Base(), Session: plan.Config.DefaultSession},
		Launcher: binding.Backend, AMQExecutable: launchAMQPath(), CallerContext: map[string]string{"amq_operation": "seat-add"},
		Intent: launchapi.LaunchIntentV1{IntentVersion: launchapi.IntentVersionV1, Participants: participants},
	}
}
