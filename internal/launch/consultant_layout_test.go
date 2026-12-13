package launch

import (
	"reflect"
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

func TestReconcileConsultantFallsBackWithoutRatioPlan(t *testing.T) {
	for _, backendName := range []string{LauncherCommands, LauncherCMux, LauncherRex} {
		t.Run(backendName, func(t *testing.T) {
			var backend Backend = &reconcileBackend{name: backendName, inspect: InspectAbsent}
			if backendName == LauncherCommands {
				backend = Commands{}
			}
			request := reconcileFixture(t, backend)
			request.Root = tmuxTestRoot(t, "collab-lead", "collab-consultant-1")
			parsed, err := ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"layout":{"type":"main"},"consultants":[{"n":1,"program":"codex","model":"gpt-5"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			request.Config = parsed
			request.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}
			result, err := Reconcile(request)
			if err != nil {
				t.Fatalf("fallback Reconcile: %v", err)
			}
			if backendName == LauncherCommands {
				if result.Outcome != OutcomeCommandsEmitted || len(result.Commands) != 2 {
					t.Fatalf("commands fallback = %#v", result)
				}
			} else if result.AggregateCode != 0 || result.Outcome != OutcomeCreated {
				t.Fatalf("backend fallback = %#v", result)
			}
			placement := result.Placement
			if placement.ReasonCode != PlacementFallbackReason || placement.Effective.Layout != PlacementLayoutColumns ||
				len(placement.Effective.ConsultantNs) != 0 || placement.Requested == nil || !reflect.DeepEqual(placement.Requested.ConsultantNs, []int{1}) {
				t.Fatalf("fallback placement = %#v", placement)
			}
			if err := placement.Effective.Validate(); err != nil {
				t.Fatalf("effective fallback does not validate: %v", err)
			}
			if backendName != LauncherCommands {
				binding, err := LoadBinding(request.Root)
				if err != nil {
					t.Fatal(err)
				}
				history := readConsultantHistory(&binding, nil, nil)
				if _, ok := history.current[1]; !ok {
					t.Fatalf("fallback lost consultant history: %#v", binding.Placement)
				}
			}
		})
	}
}

func TestGhosttyConsultantPlacementUsesRatioPlan(t *testing.T) {
	preview, err := ResolvePlacement(LauncherGhostty, &Placement{Layout: PlacementLayoutMain, ConsultantNs: []int{1, 2}})
	if err != nil || !preview.Supported || preview.ReasonCode != "" || preview.Effective.Layout != PlacementLayoutMain ||
		preview.Effective.Target != PlacementTargetNewWindow || !reflect.DeepEqual(preview.Effective.ConsultantNs, []int{1, 2}) {
		t.Fatalf("Ghostty consultant placement = %#v, %v", preview, err)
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
