package launch

import (
	"reflect"
	"strings"
	"testing"
)

func TestConsultantMainSplitPlanUsesLeadRowRatio(t *testing.T) {
	got := mainSplitPlan(4, true)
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

func TestConsultantPlacementRefusesBackendWithoutRatioPlan(t *testing.T) {
	for _, backend := range []string{LauncherCMux, LauncherGhostty, LauncherRex, LauncherCommands} {
		t.Run(backend, func(t *testing.T) {
			_, err := ResolvePlacement(backend, &Placement{Layout: PlacementLayoutMain, Consultant: true})
			if err == nil || !strings.Contains(err.Error(), "does not support the consultant 70/30") {
				t.Fatalf("ResolvePlacement error = %v", err)
			}
		})
	}
	preview, err := ResolvePlacement(LauncherTMux, &Placement{Layout: PlacementLayoutMain, Consultant: true})
	if err != nil || !preview.Supported || preview.Effective.Target != PlacementTargetSession ||
		preview.Effective.Layout != PlacementLayoutMain || !preview.Effective.Consultant {
		t.Fatalf("tmux consultant placement = %#v, %v", preview, err)
	}
}
