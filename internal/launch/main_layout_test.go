package launch

import (
	"context"
	"reflect"
	"testing"
)

// TestMainSplitPlanTable covers the V6 happy path: exact split sequence for
// N = 1, 2, 3, 6 and 10 seats, in declaration order, no child process.
func TestMainSplitPlanTable(t *testing.T) {
	tests := []struct {
		seats int
		want  []MainSplit
	}{
		{1, nil},
		{2, []MainSplit{{0, "down"}}},
		{3, []MainSplit{{0, "down"}, {1, "down"}}},
		{6, []MainSplit{{0, "down"}, {1, "right"}, {2, "right"}, {1, "down"}, {2, "down"}}},
		{10, []MainSplit{{0, "down"}, {1, "right"}, {2, "right"}, {3, "right"}, {4, "right"}, {1, "down"}, {2, "down"}, {3, "down"}, {4, "down"}}},
	}
	for _, tt := range tests {
		got := mainSplitPlan(tt.seats)
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("mainSplitPlan(%d) = %#v, want %#v", tt.seats, got, tt.want)
		}
		for i, split := range got {
			if split.Parent < 0 || split.Parent > i {
				t.Errorf("mainSplitPlan(%d)[%d] parent %d has not been created yet", tt.seats, i, split.Parent)
			}
		}
	}
}

func TestMainNativeTmuxMapping(t *testing.T) {
	if got := tmuxSelectLayout(PlacementLayoutMain); got != "main-horizontal" {
		t.Fatalf("layout = %q", got)
	}
	if got := tmuxSplitFlag(PlacementLayoutMain); got != "-v" {
		t.Fatalf("first split = %q", got)
	}
}

func TestMainUnsupportedUsesDefaultWithReason(t *testing.T) {
	requested := &Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutMain}
	preview, err := resolveCreatePlacement(LauncherCMux, CreateRequest{Placement: requested})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Effective.Layout != PlacementLayoutColumns || preview.ReasonCode != PlacementFallbackReason {
		t.Fatalf("unexpected fallback: %#v", preview)
	}
	if preview.Requested == nil || preview.Requested.Layout != PlacementLayoutMain {
		t.Fatalf("lost requested layout: %#v", preview)
	}
}

func TestMainRejectsGhosttyTargetMismatchBeforeCreate(t *testing.T) {
	_, err := resolveCreatePlacement(LauncherGhostty, CreateRequest{Placement: &Placement{
		Target: PlacementTargetSession, Layout: PlacementLayoutMain,
	}})
	if err == nil {
		t.Fatal("Ghostty unsupported target was accepted")
	}
}

func TestTmuxMainSetsHeightAndNativeLayout(t *testing.T) {
	var calls [][]string
	backend := NewTmuxBackend("")
	backend.run = func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		return "", nil
	}
	if err := backend.applyMainLayout(context.Background(), "@1", PlacementLayoutMain); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 {
		t.Fatalf("calls = %#v", calls)
	}
	if len(calls[1]) < 4 || calls[1][len(calls[1])-1] != "main-horizontal" {
		t.Fatalf("native layout missing: %#v", calls[1])
	}
	if calls[0][len(calls[0])-1] != "50%" || calls[0][len(calls[0])-2] != "main-pane-height" {
		t.Fatalf("main height not fixed at 50 percent: %#v", calls[0])
	}
}
