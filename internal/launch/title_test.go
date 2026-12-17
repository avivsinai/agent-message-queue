package launch

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestSeatTitle(t *testing.T) {
	for _, test := range []struct {
		name, session, role, handle, want string
	}{
		{name: "seat", session: "collab", handle: "builder", want: "collab/builder"},
		{name: "role", session: "collab", role: "lead", handle: "builder", want: "collab/lead-builder"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := SeatTitle(test.session, test.role, test.handle)
			if err != nil || got != test.want {
				t.Fatalf("SeatTitle = %q, %v; want %q", got, err, test.want)
			}
		})
	}
	if _, err := SeatTitle("collab", "", "builder\nrenamed"); err == nil {
		t.Fatal("control character accepted")
	}
}

func TestTmuxWindowTitle(t *testing.T) {
	agent := AgentPlan{Handle: "builder"}
	req := CreateRequest{Session: "collab", Titles: map[string]string{"builder": "collab/lead-builder"}}
	if got := tmuxWindowTitle(req, agent, false); got != "collab/lead-builder" {
		t.Fatalf("one-seat title = %q", got)
	}
	if got := tmuxWindowTitle(req, agent, true); got != "collab" {
		t.Fatalf("multi-seat title = %q", got)
	}
	if got := tmuxWindowTitle(CreateRequest{}, agent, false); got != "builder" {
		t.Fatalf("direct backend fallback = %q", got)
	}
}

func TestReconcileCarriesSeatTitles(t *testing.T) {
	backend := &reconcileBackend{name: "test"}
	req := reconcileFixture(t, backend)
	req.Config.Agents[0].LaunchRole = "lead"
	backend.createCheck = func(got CreateRequest) error {
		if got.Titles["claude"] != "collab/lead-claude" {
			return fmt.Errorf("titles = %#v", got.Titles)
		}
		return nil
	}
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.AggregateCode != 0 {
		t.Fatalf("result = %#v", result)
	}
}

func TestGhosttyCreateNamesOnlyCreatedResources(t *testing.T) {
	for _, titleFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("title_fails_%t", titleFails), func(t *testing.T) {
			backend, fake := newFakeGhosttyBackend(t)
			project := t.TempDir()
			root := tmuxTestRoot(t, "claude", "codex")
			plan := ghosttyTestPlan(project, testLaunchNonce)
			titles := map[string]string{"claude": "collab/lead-claude", "codex": "collab/codex"}
			if titleFails {
				fake.fail = "name-overrides"
			}
			var warnings []string
			backend.logf = func(format string, args ...any) {
				warnings = append(warnings, fmt.Sprintf(format, args...))
			}
			created, err := backend.Create(CreateRequest{
				ProjectRoot: project, Session: "collab", Plan: plan, Titles: titles,
				AMQPath: writeGhosttySleepAMQ(t), Root: root,
			})
			if err != nil {
				t.Fatal(err)
			}
			calls := fake.ops()
			nameIndex := indexOfGhosttyOp(calls, "name-overrides")
			if nameIndex < 0 {
				t.Fatalf("no name-overrides call: %v", calls)
			}
			lastEnter := -1
			for i, call := range calls {
				if call[0] == "send-key-enter" {
					lastEnter = i
				}
			}
			if nameIndex < lastEnter {
				t.Fatalf("titles set before agent input: %v", calls)
			}
			want := []string{"name-overrides", fake.windows[0].tabID, "collab",
				fake.windows[0].terminals[0], "collab/lead-claude",
				fake.windows[0].terminals[1], "collab/codex"}
			if !reflect.DeepEqual(calls[nameIndex], want) {
				t.Fatalf("name-overrides = %v, want %v", calls[nameIndex], want)
			}
			if titleFails && (len(warnings) != 1 || !strings.Contains(warnings[0], "launch continues")) {
				t.Fatalf("warnings = %v", warnings)
			}
			if !titleFails && len(warnings) != 0 {
				t.Fatalf("unexpected warnings = %v", warnings)
			}
			before := len(calls)
			if _, err := backend.Inspect(InspectRequest{Binding: created.Binding, Root: root}); err != nil {
				t.Fatal(err)
			}
			if indexOfGhosttyOp(fake.ops()[before:], "name-overrides") >= 0 {
				t.Fatal("inspect renamed an existing terminal")
			}
		})
	}
}
