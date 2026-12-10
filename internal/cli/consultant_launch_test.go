package cli

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestProjectPlacementConsultantSelectsLeadRowLayout(t *testing.T) {
	base := launch.ProjectConfig{Layout: launch.LayoutIntent{Type: launch.LayoutColumns}}
	if got := projectPlacement(base); got != nil {
		t.Fatalf("no-consultant placement changed: %#v", got)
	}
	base.Consultant = &launch.ProjectConsultantConfig{Program: launch.CodexProvider, Model: "gpt-astra"}
	got := projectPlacement(base)
	if got == nil || got.Layout != launch.PlacementLayoutMain || !got.Consultant {
		t.Fatalf("consultant placement = %#v", got)
	}
	if got.ConsultantCount() != 1 || got.ConsultantLegacy || len(got.ConsultantNs) != 0 {
		t.Fatalf("legacy placement encoding changed: %#v", got)
	}
	base.Consultant = nil
	base.Consultants = []launch.ProjectConsultantConfig{
		{Program: launch.CodexProvider, Model: "gpt-astra"},
		{N: 2, Program: launch.CodexProvider, Model: "gpt-astra"},
	}
	got = projectPlacement(base)
	if got == nil || got.ConsultantCount() != 2 || !got.ConsultantLegacy {
		t.Fatalf("mixed legacy placement = %#v", got)
	}
}
