//go:build darwin || linux

package launch

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReplaceSeatRefusesUngatedTargetBeforeTicketWrite(t *testing.T) {
	fixture := newSeatReplaceFixture(t, []string{"codex"}, "codex")
	fixture.req.Config.Agents[0].Adapter = CodexProvider
	fixture.req.Config.Agents[0].Command = []string{CodexProvider}
	fixture.req.Adapters = map[string]HarnessAdapter{CodexProvider: reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}}
	config := []byte(`{"version":1,"agents":["codex"],"one_way_actions":{"enabled":true}}`)
	if err := os.WriteFile(filepath.Join(fixture.req.Root.Base(), "meta", "config.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := LoadExecutionTicket(fixture.req.Root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	result := ReplaceSeat(fixture.req)
	if result.ExitCode != 6 || result.Reason != "gate_adapter_unavailable" {
		t.Fatalf("result = %#v", result)
	}
	if result.Remedy == nil || *result.Remedy != "use a harness listed by `amq gate status`, or set one_way_actions.enabled=false; see docs/one-way-actions.md" {
		t.Fatalf("remedy = %v", result.Remedy)
	}
	after, err := LoadExecutionTicket(fixture.req.Root, "codex")
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("ticket changed: before = %#v, after = %#v, err = %v", before, after, err)
	}
	if len(fixture.respawned) != 0 || len(fixture.closedPanes) != 0 {
		t.Fatalf("terminal mutation: respawned = %v, closed = %v", fixture.respawned, fixture.closedPanes)
	}
}
