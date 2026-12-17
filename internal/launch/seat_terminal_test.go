package launch

import (
	"reflect"
	"slices"
	"testing"
)

func TestLaunchReportsRexPaneOfEachSeat(t *testing.T) {
	b, fake := newFakeRexBackend(t)
	result, err := Reconcile(rexReconcileRequest(t, b))
	if err != nil || result.Outcome != OutcomeCreated {
		t.Fatalf("launch = %+v, %v", result, err)
	}
	tab := fake.launched()
	for _, agent := range result.Agents {
		pane := slices.IndexFunc(tab.Panes, func(p fakeRexPane) bool { return p.Label == agent.Handle })
		want := &AgentTerminal{Backend: LauncherRex, Tab: tab.ID, Pane: tab.Panes[pane].ID}
		if !reflect.DeepEqual(agent.Terminal, want) {
			t.Fatalf("%s terminal = %+v, want %+v", agent.Handle, agent.Terminal, want)
		}
	}
}
