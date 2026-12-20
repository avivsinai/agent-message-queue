package launch

import (
	"strings"
	"testing"
)

// Post-merge audit of #2773: with the leave disposition nothing closes, so the
// launcher-in-layout refusal must not fire before the owner is asked.
func TestProbeRexRebindLeaveIsNotRefusedForTheLauncherPane(t *testing.T) {
	b, fake := newFakeRexBackend(t)
	tab := fake.sessions[0].Windows[0]
	req := rexReconcileRequest(t, b)
	req.Placement = declaredCurrentWindow()
	if result, err := Reconcile(req); err != nil || result.Outcome != OutcomeCreated {
		t.Fatalf("launch = %+v, %v", result, err)
	}
	launcher := tab.Panes[len(tab.Panes)-1].ID
	for i := range tab.Panes {
		if tab.Panes[i].ID == launcher {
			tab.Panes[0], tab.Panes[i] = tab.Panes[i], tab.Panes[0]
			break
		}
	}
	req.Backends[LauncherRex] = rebindProfileBackend{Backend: b}
	req.Rebind = true
	asked := false
	req.ConfirmRebind = func(BindingRecord, bool) (RebindDisposition, bool, error) {
		asked = true
		return RebindLeave, true, nil
	}
	result, _ := Reconcile(req)
	if !asked && strings.Contains(result.Detail, "outside the team") {
		t.Fatalf("leave rebind refused before the disposition prompt: %q", result.Detail)
	}
}
