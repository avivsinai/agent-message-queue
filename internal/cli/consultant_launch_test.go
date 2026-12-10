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
}
