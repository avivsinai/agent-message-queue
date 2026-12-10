package launch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestNextConsultantNHonorsLegacyAndHighWater(t *testing.T) {
	legacyBinding := &BindingRecord{Placement: PlacementPreview{Effective: Placement{Layout: PlacementLayoutMain, Consultant: true}}}
	for _, test := range []struct {
		name    string
		cfg     ProjectConfig
		binding *BindingRecord
		journal *LaunchJournal
		want    int
	}{
		{name: "first", want: 1},
		{name: "legacy declaration", cfg: ProjectConfig{Consultants: []ProjectConsultantConfig{{}}}, want: 2},
		{name: "legacy binding", binding: legacyBinding, want: 2},
		{name: "removed legacy", binding: &BindingRecord{ConsultantHighWater: 1}, want: 2},
		{name: "high-water", binding: &BindingRecord{ConsultantHighWater: 4}, want: 5},
		{name: "journal above binding", binding: &BindingRecord{ConsultantHighWater: 2}, journal: &LaunchJournal{ConsultantHighWater: 3}, want: 4},
		{name: "proposed explicit above binding", cfg: ProjectConfig{Consultants: []ProjectConsultantConfig{{N: 7}}}, binding: &BindingRecord{ConsultantHighWater: 2}, want: 8},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := NextConsultantN(test.cfg, test.binding, test.journal); got != test.want {
				t.Fatalf("NextConsultantN = %d, want %d", got, test.want)
			}
		})
	}
}

func TestReconcileConsultantHighWaterSurvivesBindingCrash(t *testing.T) {
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.Root = tmuxTestRoot(t, "collab-lead", "collab-consultant-1", "collab-consultant-2")
	req.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}
	cfg, err := ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"layout":{"type":"main"},"consultants":[{"n":1,"program":"codex","model":"gpt-astra"},{"n":2,"program":"codex","model":"gpt-astra"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Config = cfg
	req.CrashHook = func(stage string) error {
		if stage == "binding_written" {
			return errors.New("stop before journal clear")
		}
		return nil
	}
	if _, err := Reconcile(req); err == nil || !strings.Contains(err.Error(), "stop before journal clear") {
		t.Fatalf("crash error = %v", err)
	}
	binding, err := LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := LoadJournal(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if binding.ConsultantHighWater != 2 || journal.ConsultantHighWater != 2 {
		t.Fatalf("crash high-water: binding=%d journal=%d", binding.ConsultantHighWater, journal.ConsultantHighWater)
	}
	if next := NextConsultantN(cfg, &binding, &journal); next != 3 {
		t.Fatalf("next n after crash = %d, want 3", next)
	}

	req.CrashHook = nil
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("recovery = %#v, %v", result, err)
	}
	binding, err = LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if binding.ConsultantHighWater != 2 || NextConsultantN(cfg, &binding, nil) != 3 {
		t.Fatalf("recovery lowered or reused identity: %#v", binding)
	}
	if _, err := LoadJournal(req.Root); !os.IsNotExist(err) {
		t.Fatalf("recovered journal was not cleared: %v", err)
	}
}

func TestReconcileConsultantAddRemoveKeepsIdentity(t *testing.T) {
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.Root = tmuxTestRoot(t, "collab-lead", "collab-consultant-1", "collab-consultant-2", "collab-consultant-3", "collab-1")
	req.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}
	parse := func(consultants string) ProjectConfig {
		t.Helper()
		raw := fmt.Sprintf(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]},{"handle":"collab-1","command":["claude"]}],"layout":{"type":"main"},"consultants":[%s]}`, consultants)
		cfg, err := ParseProjectConfig(".amq/launch.json", []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	run := func(cfg ProjectConfig) (ReconcileResult, error) {
		req.Config = cfg
		req.Fresh = true
		backend.resourceUp = false
		return Reconcile(req)
	}
	two := parse(`{"n":1,"program":"codex","model":"gpt-astra"},{"n":2,"program":"codex","model":"gpt-astra"}`)
	result, err := run(two)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("initial reconcile = %#v, %v", result, err)
	}
	binding, err := LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if binding.ConsultantHighWater != 2 || !reflect.DeepEqual(binding.Placement.Effective.ConsultantNs, []int{1, 2}) {
		t.Fatalf("initial consultant history = %#v", binding)
	}

	removed := parse(`{"n":2,"program":"codex","model":"gpt-astra"}`)
	result, err = run(removed)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("removal reconcile = %#v, %v", result, err)
	}
	if got := result.Plan.Agents[1].Handle; got != "collab-consultant-2" {
		t.Fatalf("retained consultant handle = %q", got)
	}
	binding, err = LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if binding.ConsultantHighWater != 2 || !reflect.DeepEqual(binding.Placement.Effective.ConsultantNs, []int{2}) {
		t.Fatalf("removal consultant history = %#v", binding)
	}
	next := NextConsultantN(removed, &binding, nil)
	if next != 3 {
		t.Fatalf("next consultant n = %d, want 3", next)
	}

	added := parse(fmt.Sprintf(`{"n":2,"program":"codex","model":"gpt-astra"},{"n":%d,"program":"codex","model":"gpt-astra"}`, next))
	result, err = run(added)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("addition reconcile = %#v, %v", result, err)
	}
	if got := []string{result.Plan.Agents[1].Handle, result.Plan.Agents[2].Handle}; !reflect.DeepEqual(got, []string{"collab-consultant-2", "collab-consultant-3"}) {
		t.Fatalf("added consultant handles = %v", got)
	}
	binding, err = LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if binding.ConsultantHighWater != 3 {
		t.Fatalf("addition high-water = %d, want 3", binding.ConsultantHighWater)
	}

	bindingPath := filepath.Join(req.Root.Base(), bindingDirectory, bindingFilename)
	before, err := os.ReadFile(bindingPath)
	if err != nil {
		t.Fatal(err)
	}
	creates := backend.creates
	reused := parse(`{"n":1,"program":"codex","model":"gpt-astra"}`)
	result, err = run(reused)
	if err == nil && !strings.Contains(result.Reason, "already issued") {
		t.Fatalf("reuse result = %#v, want refusal", result)
	} else if err != nil && !strings.Contains(err.Error(), "already issued") {
		t.Fatalf("reuse error = %v", err)
	}
	if backend.creates != creates {
		t.Fatalf("reuse created a pane: creates %d -> %d", creates, backend.creates)
	}
	after, readErr := os.ReadFile(bindingPath)
	if readErr != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("reuse changed binding: %v", readErr)
	}
	if _, journalErr := LoadJournal(req.Root); !os.IsNotExist(journalErr) {
		t.Fatalf("reuse wrote a journal: %v", journalErr)
	}
}
