package launchapi

import (
	"testing"

	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestPreparePreservesParticipantDisposition(t *testing.T) {
	internal := internallaunch.PrepareResult{Observations: []internallaunch.PrepareObservation{{Handle: "demo-lead", Disposition: "kept"}}}
	public := fromInternalPrepareResult(internal)
	if len(public.Observations) != 1 || public.Observations[0].Disposition != "kept" {
		t.Fatalf("public observations = %+v", public.Observations)
	}
}
