package cli

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func TestValidateSeatAddPrepareRefusesSiblingRelaunch(t *testing.T) {
	plan := launch.SeatAddPlan{Agent: launch.ProjectAgentConfig{Handle: "demo-2"}, Config: launch.ProjectConfig{Agents: []launch.ProjectAgentConfig{{Handle: "demo-lead"}, {Handle: "demo-2"}}}}
	binding := launch.BindingRecord{Resources: launch.ResourceIdentitySet{Resources: []launch.ResourceIdentity{{Agent: "demo-lead", OpaqueID: "pane:lead"}}}}
	prepared := launchapi.PrepareResultV1{Observations: []launchapi.ParticipantObservationV1{{Handle: "demo-lead", Disposition: "fresh"}, {Handle: "demo-2", Disposition: "created"}}}
	if err := validateSeatAddPrepare(plan, binding, prepared); err == nil {
		t.Fatal("sibling relaunch was accepted")
	}
}
