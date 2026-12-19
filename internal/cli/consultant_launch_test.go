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

func TestProjectPlacementReadsTheDeclaredTarget(t *testing.T) {
	cfg, err := launch.ParseProjectConfig("launch.json", []byte(`{"schema":1,"default_session":"collab",
		"layout":{"type":"columns","target":"current_window"},
		"agents":[{"handle":"claude","adapter":"claude","command":["claude"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	got := projectPlacement(cfg)
	if got == nil || got.Target != launch.PlacementTargetCurrentWindow || got.Layout != launch.PlacementLayoutColumns || got.LauncherPane != "" {
		t.Fatalf("placement = %#v", got)
	}
}
