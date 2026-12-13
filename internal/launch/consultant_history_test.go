package launch

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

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
	two := parse(`{"n":1,"program":"codex","model":"gpt-5"},{"n":2,"program":"codex","model":"gpt-5"}`)
	result, err := run(two)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("initial reconcile = %#v, %v", result, err)
	}
	removed := parse(`{"n":2,"program":"codex","model":"gpt-5"}`)
	result, err = run(removed)
	if err != nil || result.AggregateCode != 0 || result.Plan.Agents[1].Handle != "collab-consultant-2" {
		t.Fatalf("removal reconcile = %#v, %v", result, err)
	}
	added := parse(`{"n":2,"program":"codex","model":"gpt-5"},{"n":3,"program":"codex","model":"gpt-5"}`)
	result, err = run(added)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("addition reconcile = %#v, %v", result, err)
	}
	if got := []string{result.Plan.Agents[1].Handle, result.Plan.Agents[2].Handle}; !reflect.DeepEqual(got, []string{"collab-consultant-2", "collab-consultant-3"}) {
		t.Fatalf("added consultant handles = %v", got)
	}

	bindingPath := filepath.Join(req.Root.Base(), bindingDirectory, bindingFilename)
	before, err := os.ReadFile(bindingPath)
	if err != nil {
		t.Fatal(err)
	}
	creates := backend.creates
	reused := parse(`{"n":1,"program":"codex","model":"gpt-5"}`)
	result, err = run(reused)
	if err != nil || result.AggregateCode != 6 || result.Reason != "consultant_n_already_issued" || !strings.Contains(result.Remedy, "next free n is 4") {
		t.Fatalf("reuse result = %#v, %v", result, err)
	}
	if backend.creates != creates {
		t.Fatalf("reuse created a pane: creates %d -> %d", creates, backend.creates)
	}
	after, readErr := os.ReadFile(bindingPath)
	if readErr != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("reuse changed binding: %v", readErr)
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
			declarations = append(declarations, fmt.Sprintf(`{"n":%d,"program":"codex","model":"gpt-5"}`, n))
		}
		raw := fmt.Sprintf(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]},{"handle":"collab-1","command":["claude"]}],"layout":{"type":"main"},"consultants":[%s]}`, strings.Join(declarations, ","))
		cfg, err := ParseProjectConfig(".amq/launch.json", []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	req.Config = config(1, 2, 3)
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("reconcile = %#v, %v", result, err)
	}
	binding, err := LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	closeConsultantBindingForTest(t, req, backend, binding, req.Config)
	closeHistory, err := readConsultantClose(req.Root)
	if err != nil || closeHistory == nil || closeHistory.ConsultantHighWater != 3 || !reflect.DeepEqual(closeHistory.ConsultantNs, []int{1, 2, 3}) {
		t.Fatalf("close history = %#v, %v", closeHistory, err)
	}
	if err := os.Remove(filepath.Join(req.Root.Base(), bindingDirectory, lastCloseFilename)); err != nil {
		t.Fatal(err)
	}
	req.Config, req.Fresh = config(1, 2), true
	backend.resourceUp = false
	result, err = Reconcile(req)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("mailbox recovery = %#v, %v", result, err)
	}
}

func TestWriteMarkOnlyCloseCompatibility(t *testing.T) {
	t.Run("zero removes old close evidence", func(t *testing.T) {
		root := tmuxTestRoot(t, "collab-lead")
		if err := os.MkdirAll(filepath.Join(root.Base(), bindingDirectory), 0o700); err != nil {
			t.Fatal(err)
		}
		dir, err := closeStateDir(root)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writeLastClose(dir, "generation"); err != nil {
			t.Fatal(err)
		}
		if _, err := writeMarkOnlyClose(dir, consultantHistory{}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(root.Base(), bindingDirectory, lastCloseFilename)); !os.IsNotExist(err) {
			t.Fatalf("zero-mark close record remains: %v", err)
		}
	})
	t.Run("current numbers survive sole seat unlink", func(t *testing.T) {
		root := tmuxTestRoot(t, "collab-lead")
		if err := os.MkdirAll(filepath.Join(root.Base(), bindingDirectory), 0o700); err != nil {
			t.Fatal(err)
		}
		dir, err := closeStateDir(root)
		if err != nil {
			t.Fatal(err)
		}
		history := consultantHistory{highWater: 3, current: map[int]struct{}{2: {}, 3: {}}}
		if _, err := writeMarkOnlyClose(dir, history); err != nil {
			t.Fatal(err)
		}
		closed, err := readLastClose(dir)
		if err != nil || !reflect.DeepEqual(closed.ConsultantNs, []int{2, 3}) {
			t.Fatalf("mark-only close = %#v, %v", closed, err)
		}
		cfg := ProjectConfig{DefaultSession: "collab", Consultants: []ProjectConsultantConfig{{N: 2}, {N: 3}}}
		if _, err := reconcileConsultantHighWater(cfg, nil, nil, &closed); err != nil {
			t.Fatalf("same declaration after unlink: %v", err)
		}
	})
}

func TestConsultantMailboxHistoryAcceptsOnlyCanonicalNumbers(t *testing.T) {
	root := tmuxTestRoot(t, "collab-consultant-3")
	for _, handle := range []string{"collab-consultant-3", "collab-consultant-03", "collab-consultant-+4", "collab-consultant-５", "collab-consultant-10000"} {
		if err := os.MkdirAll(filepath.Join(root.Base(), "agents", handle), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	record, err := consultantMailboxHistory(root, ProjectConfig{DefaultSession: "collab"})
	if err != nil || record.ConsultantHighWater != 3 || !reflect.DeepEqual(record.ConsultantNs, []int{3}) {
		t.Fatalf("mailbox history = %#v, %v", record, err)
	}
}

func TestUnlinkWithoutConsultantHistoryDropsUnreadableClose(t *testing.T) {
	root := tmuxTestRoot(t, "collab-lead")
	if err := os.MkdirAll(filepath.Join(root.Base(), bindingDirectory), 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := closeStateDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dir.WriteFileAtomic(".", lastCloseFilename, []byte("not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lease := mustAcquireLease(t, root)
	defer func() { _ = lease.Release() }()
	if err := unlinkBindingUnderLease(root, lease); err != nil {
		t.Fatalf("unlink without consultant history: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root.Base(), bindingDirectory, lastCloseFilename)); !os.IsNotExist(err) {
		t.Fatalf("unreadable close record remains: %v", err)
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
	cfg, err = ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"layout":{"type":"main"},"consultants":[{"n":1,"program":"codex","model":"gpt-5"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Config = cfg
	req.Fresh = true
	backend.resourceUp = false
	creates := backend.creates
	result, err = Reconcile(req)
	if err != nil || result.AggregateCode != 6 || result.Reason != "consultant_close_record_unreadable" || result.Remedy == "" {
		t.Fatalf("numbered launch result = %#v, %v", result, err)
	}
	if backend.creates != creates {
		t.Fatalf("unreadable close record created a pane: %d -> %d", creates, backend.creates)
	}
}
