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
}

func TestConsultantPlacementFallsBackWithoutRatioPlan(t *testing.T) {
	for _, test := range []struct {
		backend string
		target  string
	}{
		{backend: LauncherCMux, target: PlacementTargetCurrentWindow},
		{backend: LauncherGhostty, target: PlacementTargetNewWindow},
		{backend: LauncherRex, target: PlacementTargetNewWindow},
		{backend: LauncherCommands, target: PlacementTargetSession},
	} {
		t.Run(test.backend, func(t *testing.T) {
			preview, err := ResolvePlacement(test.backend, &Placement{Layout: PlacementLayoutMain, ConsultantNs: []int{1}})
			if err != nil || !preview.Supported || preview.ReasonCode != PlacementFallbackReason ||
				preview.Effective.Layout != PlacementLayoutColumns || preview.Effective.Target != test.target ||
				!reflect.DeepEqual(preview.Effective.ConsultantNs, []int{1}) {
				t.Fatalf("fallback placement = %#v, %v", preview, err)
			}
		})
	}
	preview, err := ResolvePlacement(LauncherTMux, &Placement{Layout: PlacementLayoutMain, ConsultantNs: []int{1}})
	if err != nil || !preview.Supported || preview.Effective.Layout != PlacementLayoutMain {
		t.Fatalf("tmux consultant placement = %#v, %v", preview, err)
	}
	if _, err := ResolvePlacement(LauncherTMux, &Placement{Target: PlacementTargetSession, Layout: PlacementLayoutColumns, ConsultantNs: []int{1}}); err == nil || !strings.Contains(err.Error(), "requires the lead-row main layout") {
		t.Fatalf("consultant columns placement error = %v", err)
	}
}

func TestReconcileNormalizesConsultantAndForcesMainPlacement(t *testing.T) {
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	backend.createCheck = func(request CreateRequest) error {
		if request.Placement == nil || request.Placement.Layout != PlacementLayoutMain || !reflect.DeepEqual(request.Placement.ConsultantNs, []int{1}) {
			t.Fatalf("Reconcile create placement = %#v", request.Placement)
		}
		if len(request.Plan.Agents) != 3 || request.Plan.Agents[1].Handle != "collab-consultant-1" {
			t.Fatalf("Reconcile create agents = %#v", request.Plan.Agents)
		}
		return nil
	}
	request := reconcileFixture(t, backend)
	request.Root = tmuxTestRoot(t, "collab-lead", "collab-consultant-1", "collab-1")
	parsed, err := ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]},{"handle":"collab-1","command":["claude"]}],"layout":{"type":"columns"},"consultants":[{"n":1,"program":"codex","model":"gpt-5"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	parsed.Agents = []ProjectAgentConfig{parsed.Agents[0], parsed.Agents[2]}
	request.Config = parsed
	request.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 0 || backend.creates != 1 {
		t.Fatalf("Reconcile = %#v, creates = %d, %v", result, backend.creates, err)
	}
}
