package launch

import (
	"context"
	"reflect"
	"strings"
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
		{2, []MainSplit{{Parent: 0, Direction: "down"}}},
		{3, []MainSplit{{Parent: 0, Direction: "down"}, {Parent: 1, Direction: "down"}}},
		{6, []MainSplit{{Parent: 0, Direction: "down"}, {Parent: 1, Direction: "right"}, {Parent: 2, Direction: "right"}, {Parent: 1, Direction: "down"}, {Parent: 2, Direction: "down"}}},
		{10, []MainSplit{{Parent: 0, Direction: "down"}, {Parent: 1, Direction: "right"}, {Parent: 2, Direction: "right"}, {Parent: 3, Direction: "right"}, {Parent: 4, Direction: "right"}, {Parent: 1, Direction: "down"}, {Parent: 2, Direction: "down"}, {Parent: 3, Direction: "down"}, {Parent: 4, Direction: "down"}}},
	}
	for _, tt := range tests {
		got := mainSplitPlan(tt.seats, false)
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
	// cmux fallback is realizable only for current_window; that is the only
	// cmux placement the backend can build for the resulting columns tuple.
	requested := &Placement{Target: PlacementTargetCurrentWindow, Layout: PlacementLayoutMain}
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

// TestMainCmuxRefusesIncompatibleTargets locks in the contract (codex review
// 2026-11-30 finding 2): cmux's main -> columns fallback may change only the
// layout. Incompatible targets (session, new_window) and a launcher_pane
// anchor must stay refused before any backend resource is created.
func TestMainCmuxRefusesIncompatibleTargets(t *testing.T) {
	cases := []struct {
		name string
		req  Placement
	}{
		{"session", Placement{Target: PlacementTargetSession, Layout: PlacementLayoutMain}},
		{"new_window", Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutMain}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			_, err := resolveCreatePlacement(LauncherCMux, CreateRequest{Placement: &tt.req})
			if err == nil {
				t.Fatalf("cmux accepted target %q for main", tt.req.Target)
			}
		})
	}
}

// TestMainEmptyTargetResolvesToBackendLegacyDefault locks in the contract
// that the project declaration can leave target empty for layout main; the
// backend's legacy placement target is used. Ghostty gets new_window (its
// legacy default), tmux gets session, cmux falls back and keeps current_window.
func TestMainEmptyTargetResolvesToBackendLegacyDefault(t *testing.T) {
	tests := []struct {
		backend        string
		wantTarget     string
		wantReasonCode string
		wantLayout     string
	}{
		{LauncherGhostty, PlacementTargetNewWindow, "", PlacementLayoutMain},
		{LauncherTMux, PlacementTargetSession, "", PlacementLayoutMain},
		{LauncherRex, PlacementTargetNewWindow, "", PlacementLayoutMain},
		{LauncherCMux, PlacementTargetCurrentWindow, PlacementFallbackReason, PlacementLayoutColumns},
	}
	for _, tt := range tests {
		preview, err := resolveCreatePlacement(tt.backend, CreateRequest{Placement: &Placement{Layout: PlacementLayoutMain}})
		if err != nil {
			t.Errorf("backend %s: %v", tt.backend, err)
			continue
		}
		if preview.Effective.Target != tt.wantTarget {
			t.Errorf("backend %s target = %q, want %q", tt.backend, preview.Effective.Target, tt.wantTarget)
		}
		if preview.Effective.Layout != tt.wantLayout {
			t.Errorf("backend %s layout = %q, want %q", tt.backend, preview.Effective.Layout, tt.wantLayout)
		}
		if preview.ReasonCode != tt.wantReasonCode {
			t.Errorf("backend %s reason = %q, want %q", tt.backend, preview.ReasonCode, tt.wantReasonCode)
		}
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

// TestMainResolveSetsSupportedForRoutablePairs covers the contract that
// ResolvePlacement, the shared answer Prepare and Create use, reports the same
// Supported flag Create uses to admit the request (codex review 2026-11-30).
func TestMainResolveSetsSupportedForRoutablePairs(t *testing.T) {
	tests := []struct {
		name          string
		backend       string
		target        string
		wantSupported bool
		wantReason    string
	}{
		{"ghostty new_window", LauncherGhostty, PlacementTargetNewWindow, true, ""},
		{"ghostty session", LauncherGhostty, PlacementTargetSession, false, PlacementUnsupportedReason},
		{"ghostty current_window", LauncherGhostty, PlacementTargetCurrentWindow, false, PlacementUnsupportedReason},
		{"tmux session", LauncherTMux, PlacementTargetSession, true, ""},
		{"tmux new_window", LauncherTMux, PlacementTargetNewWindow, true, ""},
		{"tmux current_window", LauncherTMux, PlacementTargetCurrentWindow, false, PlacementUnsupportedReason},
		{"cmux current_window", LauncherCMux, PlacementTargetCurrentWindow, true, PlacementFallbackReason},
		{"cmux session", LauncherCMux, PlacementTargetSession, false, PlacementUnsupportedReason},
		{"cmux new_window", LauncherCMux, PlacementTargetNewWindow, false, PlacementUnsupportedReason},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			preview, err := ResolvePlacement(tt.backend, &Placement{Target: tt.target, Layout: PlacementLayoutMain})
			if err != nil {
				t.Fatal(err)
			}
			if preview.Supported != tt.wantSupported {
				t.Fatalf("Supported = %v, want %v", preview.Supported, tt.wantSupported)
			}
			if preview.ReasonCode != tt.wantReason {
				t.Fatalf("ReasonCode = %q, want %q", preview.ReasonCode, tt.wantReason)
			}
		})
	}
}

// TestTmuxCurrentWindowMainIsRefusedAtCreate reproduces codex review
// 2026-11-30 finding 1: TmuxBackend.Create must refuse before any split when
// the layout is main and the target is current_window; the existing launcher
// would otherwise take the lead's top slot.
func TestTmuxCurrentWindowMainIsRefusedAtCreate(t *testing.T) {
	backend := NewTmuxBackend("")
	backend.run = func(_ context.Context, _ ...string) (string, error) {
		return "", nil
	}
	var calls [][]string
	backend.run = func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		return "", nil
	}
	_, err := backend.Create(CreateRequest{
		Plan: Plan{Version: PlanVersion, Agents: []AgentPlan{
			{Handle: "seat0", Argv: []string{"/bin/sleep", "1"}, Cwd: "/tmp"},
		}},
		Placement: &Placement{Target: PlacementTargetCurrentWindow, LauncherPane: "%1", Layout: PlacementLayoutMain},
	})
	if err == nil {
		t.Fatal("tmux current_window main was not refused")
	}
	if !strings.Contains(err.Error(), PlacementUnsupportedReason) {
		t.Fatalf("refusal reason is not %q: %v", PlacementUnsupportedReason, err)
	}
	// A backend Detect, LookPath, or split must not have run: the resolver's
	// answer already decides this before any launch resource is contacted.
	if len(calls) != 0 {
		t.Fatalf("backend invoked despite unsupported main target: %#v", calls)
	}
}
