package launch

import "testing"

// Post-merge audit of #2773: a Rex layout rebound to a tmux current_window
// launcher must use REX_BLOCK, not parse the tmux pane id as a Rex block.
func TestProbeRexToTmuxCurrentWindowRebindIsNotRefusedAsARexPane(t *testing.T) {
	b, fake := newFakeRexBackend(t)
	req := rexReconcileRequest(t, b)
	if result, err := Reconcile(req); err != nil || result.Outcome != OutcomeCreated {
		t.Fatalf("launch = %+v, %v", result, err)
	}
	req.Backends[LauncherTMux] = rebindProfileBackend{Backend: req.Backends[LauncherTMux], launcher: "%1"}
	t.Setenv("REX_BLOCK", fake.sessions[1].Windows[0].Panes[0].ID)
	req.Launcher, req.Rebind, req.Placement = LauncherTMux, true, declaredCurrentWindow()
	req.ConfirmRebind = func(BindingRecord, bool) (RebindDisposition, bool, error) { return RebindClose, true, nil }
	result, err := Reconcile(req)
	// The fake tmux create may fail afterwards; only the pre-close refusal is the defect.
	_ = err
	if result.Reason == PlacementUnsupportedReason {
		t.Fatalf("rebind refused: reason=%q detail=%q err=%v", result.Reason, result.Detail, err)
	}
}
