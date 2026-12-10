package launch

import (
	"reflect"
	"strings"
	"testing"
)

func TestConsultantMainSplitPlanUsesLeadRowRatio(t *testing.T) {
	got := mainSplitPlan(4, 1)
	want := []MainSplit{
		{Parent: 0, Direction: "right", Percentage: 30},
		{Parent: 0, Direction: "down", Full: true},
		{Parent: 2, Direction: "right"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("consultant split plan = %#v, want %#v", got, want)
	}
	for i, split := range got {
		if split.Parent < 0 || split.Parent > i {
			t.Fatalf("split %d uses parent %d before that pane exists", i, split.Parent)
		}
	}
}

func TestConsultantCountIncludesLegacyAndNumberedDeclarations(t *testing.T) {
	placement := Placement{Consultant: true, ConsultantLegacy: true, ConsultantNs: []int{2}}
	if got := placement.ConsultantCount(); got != 2 {
		t.Fatalf("legacy plus numbered consultant count = %d, want 2", got)
	}
}

func TestConsultantPlacementRefusesBackendWithoutRatioPlan(t *testing.T) {
	for _, backend := range []string{LauncherCMux, LauncherRex, LauncherCommands} {
		t.Run(backend, func(t *testing.T) {
			_, err := ResolvePlacement(backend, &Placement{Layout: PlacementLayoutMain, Consultant: true})
			if err == nil || !strings.Contains(err.Error(), "does not support the consultant 70/30") {
				t.Fatalf("ResolvePlacement error = %v", err)
			}
		})
	}
	ghostty, err := ResolvePlacement(LauncherGhostty, &Placement{Layout: PlacementLayoutMain, Consultant: true})
	if err != nil || !ghostty.Supported || ghostty.Effective.Target != PlacementTargetNewWindow {
		t.Fatalf("ghostty consultant placement = %#v, %v", ghostty, err)
	}
	preview, err := ResolvePlacement(LauncherTMux, &Placement{Layout: PlacementLayoutMain, Consultant: true})
	if err != nil || !preview.Supported || preview.Effective.Target != PlacementTargetSession ||
		preview.Effective.Layout != PlacementLayoutMain || !preview.Effective.Consultant {
		t.Fatalf("tmux consultant placement = %#v, %v", preview, err)
	}
	if _, err := ResolvePlacement(LauncherTMux, &Placement{Target: PlacementTargetSession, Layout: PlacementLayoutColumns, Consultant: true}); err == nil || !strings.Contains(err.Error(), "requires the lead-row main layout") {
		t.Fatalf("consultant columns placement error = %v", err)
	}
}

func TestReconcileNormalizesConsultantAndForcesMainPlacement(t *testing.T) {
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	backend.createCheck = func(request CreateRequest) error {
		if request.Placement == nil || !request.Placement.Consultant || request.Placement.Layout != PlacementLayoutMain {
			t.Fatalf("Reconcile create placement = %#v", request.Placement)
		}
		if len(request.Plan.Agents) != 3 || request.Plan.Agents[0].Handle != "collab-lead" ||
			request.Plan.Agents[1].Handle != "collab-consultant" || request.Plan.Agents[2].Handle != "collab-1" {
			t.Fatalf("Reconcile create agents = %#v", request.Plan.Agents)
		}
		return nil
	}
	request := reconcileFixture(t, backend)
	request.Root = tmuxTestRoot(t, "collab-lead", "collab-consultant", "collab-1")
	parsed, err := ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]},{"handle":"collab-1","command":["claude"]}],"layout":{"type":"columns"},"consultant":{"program":"codex","model":"gpt-astra"}}`))
	if err != nil {
		t.Fatal(err)
	}
	// Reconcile receives the declaration form, without an already-derived seat.
	parsed.Agents = []ProjectAgentConfig{parsed.Agents[0], parsed.Agents[2]}
	request.Config = parsed
	request.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}
	result, err := Reconcile(request)
	if err != nil {
		t.Fatal(err)
	}
	if result.AggregateCode != 0 || backend.creates != 1 {
		t.Fatalf("Reconcile = %#v, creates = %d", result, backend.creates)
	}
}
