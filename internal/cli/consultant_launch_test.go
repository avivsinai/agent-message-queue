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
	base.Consultants = []launch.ProjectConsultantConfig{
		{N: 1, Program: launch.CodexProvider, Model: "gpt-5"},
		{N: 2, Program: launch.CodexProvider, Model: "gpt-5"},
	}
	got := projectPlacement(base)
	if got == nil || got.Layout != launch.PlacementLayoutMain || got.ConsultantCount() != 2 {
		t.Fatalf("consultant placement = %#v", got)
	}
}
