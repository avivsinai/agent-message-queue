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

func TestMainSplitFirstRow(t *testing.T) {
	for seats, want := range map[int]int{1: 0, 2: 1, 3: 1, 6: 3, 10: 5} {
		if got := mainSplitFirstRow(seats); got != want {
			t.Errorf("mainSplitFirstRow(%d) = %d, want %d", seats, got, want)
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

// TestMainSizesResizesWhenLowerRowsDominate covers V3 step 4: after equalize
// with two lower rows the lead can hold less than half the window; resize it.
func TestMainSizesResizesWhenLowerRowsDominate(t *testing.T) {
	// 6 seats: 3 in the first lower row, 2 in the second. After equalize on
	// a 90-row window Ghostty gives top 30 and each lower row 30.
	sizes := []TerminalSize{
		{Row: 30, Col: 120},                                        // lead
		{Row: 30, Col: 40}, {Row: 30, Col: 40}, {Row: 30, Col: 40}, // first lower row
		{Row: 30, Col: 60}, {Row: 30, Col: 60}, // second lower row
	}
	measured, err := measureMainSizes(sizes, 3)
	if err != nil {
		t.Fatal(err)
	}
	if measured.TopRows != 30 {
		t.Fatalf("top rows = %d", measured.TopRows)
	}
	rows := measured.MainRowsForResize()
	if rows != 45 {
		t.Fatalf("resize rows = %d, want 45 (half of 90)", rows)
	}
	var resizedTo uint16
	if err := resizeMainTop("lead-id", rows, func(id string, size TerminalSize) error {
		if id != "lead-id" {
			t.Fatalf("wrong terminal resized: %q", id)
		}
		resizedTo = size.Row
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if resizedTo != 45 {
		t.Fatalf("resized to %d, want 45", resizedTo)
	}
}

func TestMainSizesNoResizeWhenTopAlreadyDominates(t *testing.T) {
	// 2 seats: 1 lower row of 1 seat. After equalize top=45, lower=45: top has half.
	sizes := []TerminalSize{{Row: 45, Col: 120}, {Row: 45, Col: 120}}
	measured, err := measureMainSizes(sizes, 1)
	if err != nil {
		t.Fatal(err)
	}
	if rows := measured.MainRowsForResize(); rows != 0 {
		t.Fatalf("expected no resize, got %d", rows)
	}
}
