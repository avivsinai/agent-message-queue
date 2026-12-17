package launch

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"
)

func TestLaunchReportsRexPaneOfEachSeat(t *testing.T) {
	b, fake := newFakeRexBackend(t)
	request := rexReconcileRequest(t, b)
	// Review of #2655: another launch can publish its own binding before this
	// one returns. The result still names the panes that this launch opened.
	request.CrashHook = func(stage string) error {
		if stage != "journal_cleared" {
			return nil
		}
		other, err := LoadBinding(request.Root)
		if err != nil {
			return err
		}
		for i, resource := range other.Resources.Resources {
			if resource.Agent != "" {
				other.Resources.Resources[i].OpaqueID = rexBlockPrefix + "019c5a10-75d8-7eef-8db7-0000000000ff"
			}
		}
		data, err := json.Marshal(other)
		if err != nil {
			return err
		}
		return os.WriteFile(BindingPath(request.Root.Base()), data, 0o600)
	}
	result, err := Reconcile(request)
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
