package launch

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func mustNextConsultantN(t *testing.T, cfg ProjectConfig, binding *BindingRecord, journal *LaunchJournal, closes ...closeRecord) int {
	t.Helper()
	next, err := NextConsultantN(cfg, binding, journal, closes...)
	if err != nil {
		t.Fatal(err)
	}
	return next
}

func TestNextConsultantNHonorsLegacyAndHighWater(t *testing.T) {
	legacyBinding := &BindingRecord{Placement: PlacementPreview{Effective: Placement{Layout: PlacementLayoutMain, Consultant: true}}}
	for _, test := range []struct {
		name    string
		cfg     ProjectConfig
		binding *BindingRecord
		journal *LaunchJournal
		closed  *closeRecord
		want    int
		wantErr string
	}{
		{name: "first", want: 1},
		{name: "legacy declaration", cfg: ProjectConfig{Consultants: []ProjectConsultantConfig{{}}}, want: 2},
		{name: "legacy binding", binding: legacyBinding, want: 2},
		{name: "removed legacy", binding: &BindingRecord{ConsultantHighWater: 1}, want: 2},
		{name: "high-water", binding: &BindingRecord{ConsultantHighWater: 4}, want: 5},
		{name: "journal above binding", binding: &BindingRecord{ConsultantHighWater: 2}, journal: &LaunchJournal{ConsultantHighWater: 3}, want: 4},
		{name: "last close", closed: &closeRecord{ConsultantHighWater: 4}, want: 5},
		{name: "proposed explicit above binding", cfg: ProjectConfig{Consultants: []ProjectConsultantConfig{{N: 7}}}, binding: &BindingRecord{ConsultantHighWater: 2}, want: 8},
		{name: "exhausted", binding: &BindingRecord{ConsultantHighWater: consultantMaxN}, wantErr: "consultant identity space exhausted"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var closes []closeRecord
			if test.closed != nil {
				closes = append(closes, *test.closed)
			}
			got, err := NextConsultantN(test.cfg, test.binding, test.journal, closes...)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) || got != 0 {
					t.Fatalf("NextConsultantN = %d, %v; want %s", got, err, test.wantErr)
				}
				return
			}
			if err != nil || got != test.want {
				t.Fatalf("NextConsultantN = %d, %v; want %d", got, err, test.want)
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
	if next := mustNextConsultantN(t, cfg, &binding, &journal); next != 3 {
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
	if binding.ConsultantHighWater != 2 || mustNextConsultantN(t, cfg, &binding, nil) != 3 {
		t.Fatalf("recovery lowered or reused identity: %#v", binding)
	}
	if _, err := LoadJournal(req.Root); !os.IsNotExist(err) {
		t.Fatalf("recovered journal was not cleared: %v", err)
	}
}

func TestReconcileConsultantAddRemoveKeepsIdentity(t *testing.T) {
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.Root = tmuxTestRoot(t, "collab-lead", "collab-consultant-1", "collab-consultant-2", "collab-1")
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
	next := mustNextConsultantN(t, removed, &binding, nil)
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

func TestReconcileConsultantHighWaterUsesPreDeclarationMark(t *testing.T) {
	cfg := ProjectConfig{Consultants: []ProjectConsultantConfig{{N: 2}, {N: 1}}}
	highWater, err := reconcileConsultantHighWater(cfg, nil, nil, nil)
	if err != nil || highWater != 2 {
		t.Fatalf("reverse-order declarations: high-water %d, %v; want 2, nil", highWater, err)
	}
}

type consultantCloseBackend struct{ Backend }

func (consultantCloseBackend) Close(req CloseRequest) (CloseResult, error) {
	closed := make([]string, 0, len(req.Binding.Resources.Resources))
	for _, resource := range req.Binding.Resources.Resources {
		if resource.Agent != "" {
			closed = append(closed, strings.TrimPrefix(resource.OpaqueID, "tmux:v1:pane:"))
		}
	}
	return CloseResult{Outcome: OutcomeClosed, Closed: closed}, nil
}

func closeConsultantBindingForTest(t *testing.T, req ReconcileRequest, backend *reconcileBackend, binding BindingRecord, cfg ProjectConfig) {
	t.Helper()
	binding.Resources.Resources = make([]ResourceIdentity, 0, len(cfg.Agents))
	for i, agent := range cfg.Agents {
		binding.Resources.Resources = append(binding.Resources.Resources, ResourceIdentity{OpaqueID: fmt.Sprintf("tmux:v1:pane:%%%d", i+1), Agent: agent.Handle})
	}
	lease := mustAcquireLease(t, req.Root)
	if err := WriteBinding(req.Root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	closed := CloseLayout(LayoutCloseRequest{Root: req.Root, Session: "collab", Generation: binding.EffectiveGeneration(),
		Backends:     map[string]Backend{LauncherTMux: consultantCloseBackend{backend}},
		CheckRuntime: func(*fsq.DeliveryRoot, []LayoutCloseTarget) (string, string, error) { return "", "", nil }})
	if closed.ExitCode != 0 || closed.Binding != "removed" {
		t.Fatalf("close = %#v", closed)
	}
}

func TestReconcileConsultantHighWaterSurvivesClose(t *testing.T) {
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.Root = tmuxTestRoot(t, "collab-lead", "collab-consultant-1", "collab-consultant-2", "collab-consultant-3", "collab-1")
	req.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}
	config := func(ns ...int) ProjectConfig {
		declarations := make([]string, 0, len(ns))
		for _, n := range ns {
			declarations = append(declarations, fmt.Sprintf(`{"n":%d,"program":"codex","model":"gpt-astra"}`, n))
		}
		raw := fmt.Sprintf(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]},{"handle":"collab-1","command":["claude"]}],"layout":{"type":"main"},"consultants":[%s]}`, strings.Join(declarations, ","))
		cfg, err := ParseProjectConfig(".amq/launch.json", []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	run := func(cfg ProjectConfig) {
		t.Helper()
		req.Config = cfg
		req.Fresh = true
		backend.resourceUp = false
		result, err := Reconcile(req)
		if err != nil || result.AggregateCode != 0 {
			t.Fatalf("reconcile = %#v, %v", result, err)
		}
	}
	run(config(1, 2, 3))
	binding, err := LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	closeConsultantBindingForTest(t, req, backend, binding, config(1, 2, 3))
	closeHistory, err := readConsultantClose(req.Root)
	if err != nil || closeHistory == nil || closeHistory.ConsultantHighWater != 3 {
		t.Fatalf("close history = %#v, %v", closeHistory, err)
	}
	if next := mustNextConsultantN(t, config(1, 2), nil, nil, *closeHistory); next != 4 {
		t.Fatalf("next n after close = %d, want 4", next)
	}
	// G2: retained mailboxes preserve the mark even if the close file is deleted.
	if err := os.Remove(filepath.Join(req.Root.Base(), bindingDirectory, lastCloseFilename)); err != nil {
		t.Fatal(err)
	}
	run(config(1, 2))
	binding, err = LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if next := mustNextConsultantN(t, config(1, 2), &binding, nil); next != 4 {
		t.Fatalf("next n after relaunch = %d, want 4", next)
	}
	req.Config = config(1, 2, 3)
	req.Fresh = true
	backend.resourceUp = false
	creates := backend.creates
	result, err := Reconcile(req)
	if err == nil || !strings.Contains(err.Error(), "already issued") {
		t.Fatalf("reuse result = %#v, %v", result, err)
	}
	if backend.creates != creates {
		t.Fatalf("reuse created a pane: %d -> %d", creates, backend.creates)
	}
}

func TestLegacyConsultantCloseBlocksNumberedOne(t *testing.T) {
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.Root = tmuxTestRoot(t, "collab-lead", "collab-consultant")
	req.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}
	legacy, err := ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"layout":{"type":"main"},"consultant":{"program":"codex","model":"gpt-astra"}}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Config = legacy
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("legacy launch = %#v, %v", result, err)
	}
	binding, err := LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	closeConsultantBindingForTest(t, req, backend, binding, legacy)
	// H1c: setup retains and creates mailboxes, but they do not activate n=1.
	if err := os.Mkdir(filepath.Join(req.Root.Base(), "agents", "collab-consultant-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	numbered, err := ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"layout":{"type":"main"},"consultants":[{"n":1,"program":"codex","model":"gpt-astra"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Config = numbered
	req.Fresh = true
	backend.resourceUp = false
	creates := backend.creates
	result, err = Reconcile(req)
	if err == nil || !strings.Contains(err.Error(), "already issued") {
		t.Fatalf("numbered n=1 after legacy close = %#v, %v", result, err)
	}
	if backend.creates != creates {
		t.Fatalf("numbered n=1 reuse created a pane: %d -> %d", creates, backend.creates)
	}
}

func TestDroppedConsultantMailboxDoesNotBecomeActive(t *testing.T) {
	parse := func(t *testing.T, ns ...int) ProjectConfig {
		t.Helper()
		declarations := make([]string, 0, len(ns))
		for _, n := range ns {
			declarations = append(declarations, fmt.Sprintf(`{"n":%d,"program":"codex","model":"gpt-astra"}`, n))
		}
		raw := fmt.Sprintf(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"layout":{"type":"main"},"consultants":[%s]}`, strings.Join(declarations, ","))
		cfg, err := ParseProjectConfig(".amq/launch.json", []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	for _, test := range []struct {
		name         string
		withoutSeats bool
	}{
		{name: "dropped number stays closed"},
		{name: "consultant-free close retains mark", withoutSeats: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
			req := reconcileFixture(t, backend)
			req.Root = tmuxTestRoot(t, "collab-lead", "collab-consultant-1", "collab-consultant-2", "collab-consultant-3")
			req.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}
			run := func(cfg ProjectConfig) {
				t.Helper()
				req.Config = cfg
				req.Fresh = true
				backend.resourceUp = false
				result, err := Reconcile(req)
				if err != nil || result.AggregateCode != 0 {
					t.Fatalf("reconcile = %#v, %v", result, err)
				}
			}
			closeCurrent := func(cfg ProjectConfig) {
				t.Helper()
				binding, err := LoadBinding(req.Root)
				if err != nil {
					t.Fatal(err)
				}
				closeConsultantBindingForTest(t, req, backend, binding, cfg)
			}
			run(parse(t, 1, 2, 3))
			closeCurrent(parse(t, 1, 2, 3))
			if test.withoutSeats {
				run(parse(t))
				closeCurrent(parse(t))
				closed, err := readConsultantClose(req.Root)
				if err != nil || closed == nil || closed.ConsultantHighWater != 3 || len(closed.ConsultantNs) != 0 {
					t.Fatalf("consultant-free close history = %#v, %v", closed, err)
				}
			} else {
				run(parse(t, 1, 2))
				closeCurrent(parse(t, 1, 2))
			}
			req.Config = parse(t, 1, 2, 3)
			req.Fresh = true
			backend.resourceUp = false
			creates := backend.creates
			result, err := Reconcile(req)
			if err == nil || !strings.Contains(err.Error(), "already issued") {
				t.Fatalf("dropped mailbox became active: %#v, %v", result, err)
			}
			if backend.creates != creates {
				t.Fatalf("dropped mailbox created a pane: %d -> %d", creates, backend.creates)
			}
		})
	}
}

func TestDeclaredConsultantMailboxDoesNotBlockAddition(t *testing.T) {
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprintf("closed=%v", closed), func(t *testing.T) {
			backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
			req := reconcileFixture(t, backend)
			req.Root = tmuxTestRoot(t, "collab-lead", "collab-consultant-1", "collab-consultant-2", "collab-consultant-3")
			req.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}
			config := func(ns ...int) ProjectConfig {
				declarations := make([]string, 0, len(ns))
				for _, n := range ns {
					declarations = append(declarations, fmt.Sprintf(`{"n":%d,"program":"codex","model":"gpt-astra"}`, n))
				}
				raw := fmt.Sprintf(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"layout":{"type":"main"},"consultants":[%s]}`, strings.Join(declarations, ","))
				cfg, err := ParseProjectConfig(".amq/launch.json", []byte(raw))
				if err != nil {
					t.Fatal(err)
				}
				return cfg
			}
			run := func(cfg ProjectConfig) {
				t.Helper()
				req.Config = cfg
				req.Fresh = true
				backend.resourceUp = false
				result, err := Reconcile(req)
				if err != nil || result.AggregateCode != 0 {
					t.Fatalf("reconcile = %#v, %v", result, err)
				}
			}
			run(config(1, 2, 3))
			if closed {
				binding, err := LoadBinding(req.Root)
				if err != nil {
					t.Fatal(err)
				}
				closeConsultantBindingForTest(t, req, backend, binding, config(1, 2, 3))
			}
			// K1: setup provisions the declared n=4 mailbox before launch.
			if err := os.Mkdir(filepath.Join(req.Root.Base(), "agents", "collab-consultant-4"), 0o700); err != nil {
				t.Fatal(err)
			}
			run(config(1, 2, 3, 4))
			binding, err := LoadBinding(req.Root)
			if err != nil || binding.ConsultantHighWater != 4 {
				t.Fatalf("added consultant binding = %#v, %v", binding, err)
			}
		})
	}
}

func TestUnlinkBindingKeepsMarkOnlyCloseRecord(t *testing.T) {
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.Root = tmuxTestRoot(t, "collab-lead", "collab-consultant-1", "collab-consultant-2", "collab-consultant-3")
	req.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}
	config := func(ns ...int) ProjectConfig {
		declarations := make([]string, 0, len(ns))
		for _, n := range ns {
			declarations = append(declarations, fmt.Sprintf(`{"n":%d,"program":"codex","model":"gpt-astra"}`, n))
		}
		raw := fmt.Sprintf(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"layout":{"type":"main"},"consultants":[%s]}`, strings.Join(declarations, ","))
		cfg, err := ParseProjectConfig(".amq/launch.json", []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	run := func(cfg ProjectConfig) {
		t.Helper()
		req.Config = cfg
		req.Fresh = true
		backend.resourceUp = false
		result, err := Reconcile(req)
		if err != nil || result.AggregateCode != 0 {
			t.Fatalf("reconcile = %#v, %v", result, err)
		}
	}
	run(config(1, 2, 3))
	binding, err := LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	closeConsultantBindingForTest(t, req, backend, binding, config(1, 2, 3))
	run(config())
	lease := mustAcquireLease(t, req.Root)
	if err := unlinkBindingUnderLease(req.Root, lease); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	closed, err := readConsultantClose(req.Root)
	if err != nil || closed == nil || closed.ConsultantHighWater != 3 || closed.Generation != "" || !closed.ClosedAt.IsZero() || len(closed.ConsultantNs) != 0 {
		t.Fatalf("mark-only close record = %#v, %v", closed, err)
	}
	req.Config = config(1, 2, 3)
	req.Fresh = true
	backend.resourceUp = false
	creates := backend.creates
	result, err := Reconcile(req)
	if err == nil || !strings.Contains(err.Error(), "already issued") {
		t.Fatalf("launch after unlink = %#v, %v", result, err)
	}
	if backend.creates != creates {
		t.Fatalf("mark loss created a pane: %d -> %d", creates, backend.creates)
	}
}

func TestUnlinkBindingTakesMarkFromEverySource(t *testing.T) {
	for _, source := range []string{"binding", "journal", "close"} {
		t.Run(source, func(t *testing.T) {
			backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
			req := reconcileFixture(t, backend)
			req.Root = tmuxTestRoot(t, "collab-lead", "collab-consultant-1", "collab-consultant-2", "collab-consultant-3")
			req.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}
			cfg, err := ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"layout":{"type":"main"},"consultants":[{"n":1,"program":"codex","model":"gpt-astra"},{"n":2,"program":"codex","model":"gpt-astra"},{"n":3,"program":"codex","model":"gpt-astra"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Config = cfg
			if source == "journal" {
				req.CrashHook = func(stage string) error {
					if stage == "binding_written" {
						return errors.New("retain journal")
					}
					return nil
				}
				if _, err := Reconcile(req); err == nil {
					t.Fatal("journal crash setup succeeded")
				}
				if err := os.Remove(filepath.Join(req.Root.Base(), bindingDirectory, bindingFilename)); err != nil {
					t.Fatal(err)
				}
			} else {
				result, err := Reconcile(req)
				if err != nil || result.AggregateCode != 0 {
					t.Fatalf("source setup = %#v, %v", result, err)
				}
				if source == "close" {
					binding, err := LoadBinding(req.Root)
					if err != nil {
						t.Fatal(err)
					}
					closeConsultantBindingForTest(t, req, backend, binding, cfg)
				}
			}
			lease := mustAcquireLease(t, req.Root)
			if err := unlinkBindingUnderLease(req.Root, lease); err != nil {
				t.Fatal(err)
			}
			if source == "journal" {
				if err := os.Remove(JournalPath(req.Root.Base())); err != nil {
					t.Fatal(err)
				}
			}
			if err := lease.Release(); err != nil {
				t.Fatal(err)
			}
			closed, err := readConsultantClose(req.Root)
			if err != nil || closed == nil || closed.ConsultantHighWater != 3 || closed.Generation != "" || !closed.ClosedAt.IsZero() || len(closed.ConsultantNs) != 0 {
				t.Fatalf("mark-only close record = %#v, %v", closed, err)
			}
			creates := backend.creates
			result, err := Reconcile(req)
			if err == nil || !strings.Contains(err.Error(), "already issued") {
				t.Fatalf("launch after %s-only unlink = %#v, %v", source, result, err)
			}
			if backend.creates != creates {
				t.Fatalf("%s-only mark loss created a pane: %d -> %d", source, creates, backend.creates)
			}
		})
	}
}

func TestCloseRecordRejectsMixedMarkOnlyEvidence(t *testing.T) {
	for _, record := range []closeRecord{
		{Version: lastCloseVersion, ConsultantHighWater: 3, ConsultantNs: []int{1}},
		{Version: lastCloseVersion, ConsultantHighWater: 3, ClosedAt: time.Now().UTC()},
		{Version: lastCloseVersion, ConsultantHighWater: 3, Generation: "generation"},
	} {
		if err := record.validate(); err == nil {
			t.Fatalf("mixed mark-only record was accepted: %#v", record)
		}
	}
}

func TestConsultantMailboxRecoveryLogsOnlyUndeclared(t *testing.T) {
	var output strings.Builder
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	cfg := ProjectConfig{DefaultSession: "collab", Consultants: []ProjectConsultantConfig{{N: 1}, {N: 2}}}
	declared := closeRecord{ConsultantHighWater: 2, ConsultantNs: []int{1, 2}}
	if _, err := reconcileConsultantHighWater(cfg, nil, nil, nil, declared); err != nil {
		t.Fatal(err)
	}
	if output.Len() != 0 {
		t.Fatalf("declared first-launch mailboxes logged %q", output.String())
	}
	output.Reset()
	earlier := closeRecord{ConsultantHighWater: 3, ConsultantNs: []int{1, 2, 3}}
	if _, err := reconcileConsultantHighWater(cfg, nil, nil, nil, earlier); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(output.String(), "no consultant launch history; treating retained consultant mailboxes as earlier consultants"); got != 1 {
		t.Fatalf("total-loss recovery log count = %d, output %q", got, output.String())
	}
	output.Reset()
	legacy := closeRecord{ConsultantHighWater: 1, ConsultantLegacy: true}
	if _, err := reconcileConsultantHighWater(ProjectConfig{DefaultSession: "collab"}, nil, nil, nil, legacy); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(output.String(), "no consultant launch history; treating retained consultant mailboxes as earlier consultants"); got != 1 {
		t.Fatalf("legacy recovery log count = %d, output %q", got, output.String())
	}
}

func TestTotalLossMailboxRaisesHighWater(t *testing.T) {
	cfg := ProjectConfig{DefaultSession: "collab", Consultants: []ProjectConsultantConfig{{N: 1}, {N: 2}}}
	mailbox := closeRecord{ConsultantHighWater: 4, ConsultantNs: []int{1, 2, 4}}
	mark, err := reconcileConsultantHighWater(cfg, nil, nil, nil, mailbox)
	if err != nil || mark != 4 {
		t.Fatalf("total-loss high-water = %d, %v; want 4, nil", mark, err)
	}
	if next := mustNextConsultantN(t, cfg, nil, nil, mailbox); next != 5 {
		t.Fatalf("next n after total-loss mailbox history = %d, want 5", next)
	}
}

func TestWriteLastCloseRetainsLegacyConsultant(t *testing.T) {
	root := tmuxTestRoot(t, "collab-lead")
	if err := os.MkdirAll(filepath.Join(root.Base(), bindingDirectory), 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := closeStateDir(root)
	if err != nil {
		t.Fatal(err)
	}
	binding := BindingRecord{Placement: PlacementPreview{Effective: Placement{Layout: PlacementLayoutMain, Consultant: true}}}
	record, err := writeLastClose(dir, "generation", binding)
	if err != nil {
		t.Fatal(err)
	}
	if record.ConsultantHighWater != 1 || !record.ConsultantLegacy {
		t.Fatalf("legacy close record = %#v, want n=1 legacy", record)
	}
}

func TestConsultantMailboxHighWaterIncludesLegacy(t *testing.T) {
	root := tmuxTestRoot(t, "collab-consultant")
	cfg := ProjectConfig{DefaultSession: "collab"}
	mailbox, err := consultantMailboxHistory(root, cfg)
	if err != nil || mailbox.ConsultantHighWater != 1 || !mailbox.ConsultantLegacy {
		t.Fatalf("legacy mailbox history = %#v, %v; want n=1 legacy", mailbox, err)
	}
	for _, handle := range []string{"collab-consultant-3", "other-consultant-9"} {
		if err := os.Mkdir(filepath.Join(root.Base(), "agents", handle), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	mailbox, err = consultantMailboxHistory(root, cfg)
	if err != nil || mailbox.ConsultantHighWater != 3 {
		t.Fatalf("numbered mailbox history = %#v, %v; want n=3", mailbox, err)
	}
}

func TestConsultantMailboxRejectsNonNumericSuffixes(t *testing.T) {
	for _, suffix := range []string{"+3", "-3", " 3", "3 ", "٣", "03"} {
		t.Run(suffix, func(t *testing.T) {
			root := tmuxTestRoot(t, "collab-lead")
			if err := os.Mkdir(filepath.Join(root.Base(), "agents", "collab-consultant-"+suffix), 0o700); err != nil {
				t.Fatal(err)
			}
			record, err := consultantMailboxHistory(root, ProjectConfig{DefaultSession: "collab"})
			if err != nil {
				t.Fatal(err)
			}
			if record.ConsultantHighWater != 0 || len(record.ConsultantNs) != 0 {
				t.Fatalf("noncanonical mailbox changed allocation history: %#v", record)
			}
		})
	}
}

func TestConsultantMailboxSkipsUnsafeEntries(t *testing.T) {
	root := tmuxTestRoot(t, "collab-consultant-3")
	agents := filepath.Join(root.Base(), "agents")
	if err := os.Mkdir(filepath.Join(agents, "collab-consultant-9223372036854775807"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agents, "collab-consultant-4"), []byte("not a mailbox"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("collab-consultant-3", filepath.Join(agents, "collab-consultant-5")); err != nil {
		t.Fatal(err)
	}
	mailbox, err := consultantMailboxHistory(root, ProjectConfig{DefaultSession: "collab"})
	if err != nil {
		t.Fatal(err)
	}
	if mailbox.ConsultantHighWater != 3 || !reflect.DeepEqual(mailbox.ConsultantNs, []int{3}) {
		t.Fatalf("unsafe mailbox entries changed history: %#v", mailbox)
	}
	cfg := ProjectConfig{Consultants: []ProjectConsultantConfig{{N: 3}}}
	if next := mustNextConsultantN(t, cfg, nil, nil, mailbox); next != 4 {
		t.Fatalf("next n after unsafe mailbox entries = %d, want 4", next)
	}
}

func TestConsultantCloseRecordErrorOnlyBlocksNumberedLaunch(t *testing.T) {
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.Root = tmuxTestRoot(t, "collab-lead", "collab-consultant-1")
	req.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}
	if err := os.MkdirAll(filepath.Join(req.Root.Base(), bindingDirectory), 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := closeStateDir(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dir.WriteFileAtomic(".", lastCloseFilename, []byte("not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Config = cfg
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("consultant-free launch was blocked: %#v, %v", result, err)
	}
	cfg, err = ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"layout":{"type":"main"},"consultants":[{"n":1,"program":"codex","model":"gpt-astra"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Config = cfg
	req.Fresh = true
	backend.resourceUp = false
	creates := backend.creates
	result, err = Reconcile(req)
	if err == nil || !strings.Contains(err.Error(), "unreadable last-close record") {
		t.Fatalf("numbered launch error = %#v, %v", result, err)
	}
	if backend.creates != creates {
		t.Fatalf("unreadable close record created a pane: %d -> %d", creates, backend.creates)
	}
}
