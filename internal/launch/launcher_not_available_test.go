package launch

import (
	"encoding/json"
	"strings"
	"testing"
)

type unavailableLauncherBackend struct {
	Backend
	name   string
	reason string
}

func (b *unavailableLauncherBackend) Detect() DetectResult {
	return DetectResult{Available: false, Profile: Profile{Backend: b.name, Platform: "test", Version: 1, Capabilities: []Capability{CapCreate}},
		Degradations: []Degradation{{Capability: CapCreate, Reason: b.reason}}}
}

// Regression: a launch with no usable launcher answered only
// launcher_not_available, without the tried launchers or their reasons.
func TestLauncherNotAvailableNamesTriedLaunchers(t *testing.T) {
	t.Run("automatic", func(t *testing.T) {
		req := reconcileFixture(t, &reconcileBackend{name: "test", inspect: InspectAbsent})
		req.Session = "demo"
		req.Backends = map[string]Backend{
			LauncherTMux:     &unavailableLauncherBackend{name: LauncherTMux, reason: "tmux probe refused: test socket unavailable"},
			LauncherCommands: &unavailableLauncherBackend{name: LauncherCommands, reason: "commands probe refused: test terminal unavailable"},
		}
		req.Preferences = []string{LauncherTMux, LauncherCommands}
		req.Launcher = LauncherAuto
		result := ReconcileResult{}
		if _, _, _, _, err := chooseReconcileBackend(&req, nil, nil, BindingRecord{}, false, false, false, &result, new(bool)); err != nil {
			t.Fatalf("choose backend: %v", err)
		}
		if result.Reason != "launcher_not_available" || result.Outcome != OutcomeActionRequired {
			t.Fatalf("result = %+v", result)
		}
		want := "tried tmux: tmux probe refused: test socket unavailable, commands: commands probe refused: test terminal unavailable"
		if result.Evidence != want || result.Detail != "" {
			t.Fatalf("evidence = %q, detail = %q; want evidence %q and empty detail", result.Evidence, result.Detail, want)
		}
		if result.Remedy != "Start one of the tried launchers and retry amq launch --session demo." {
			t.Fatalf("remedy = %q", result.Remedy)
		}
		var document map[string]any
		encoded, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(encoded, &document); err != nil {
			t.Fatal(err)
		}
		if document["evidence"] != want {
			t.Fatalf("JSON evidence = %v, want %q", document["evidence"], want)
		}
	})
	t.Run("automatic with commands alternative", func(t *testing.T) {
		req := reconcileFixture(t, &reconcileBackend{name: "test", inspect: InspectAbsent})
		req.Session = "demo"
		req.Backends = map[string]Backend{LauncherTMux: &unavailableLauncherBackend{name: LauncherTMux, reason: "tmux probe refused"}}
		req.Preferences = []string{LauncherTMux}
		req.Launcher = LauncherAuto
		result := ReconcileResult{}
		if _, _, _, _, err := chooseReconcileBackend(&req, nil, nil, BindingRecord{}, false, false, false, &result, new(bool)); err != nil {
			t.Fatalf("choose backend: %v", err)
		}
		if !strings.Contains(result.Remedy, "amq launch --session demo --launcher commands") {
			t.Fatalf("remedy = %q", result.Remedy)
		}
	})
	t.Run("bound launcher has no commands alternative", func(t *testing.T) {
		req := reconcileFixture(t, &reconcileBackend{name: "test", inspect: InspectAbsent})
		req.Session = "demo"
		req.Backends = map[string]Backend{LauncherTMux: &unavailableLauncherBackend{name: LauncherTMux, reason: "tmux probe refused"}}
		req.Launcher = LauncherAuto
		result := ReconcileResult{}
		binding := BindingRecord{Backend: LauncherTMux}
		if _, _, _, _, err := chooseReconcileBackend(&req, nil, nil, binding, true, false, false, &result, new(bool)); err != nil {
			t.Fatalf("choose backend: %v", err)
		}
		if result.Remedy != "Start tmux and retry amq launch --session demo." || strings.Contains(result.Remedy, "--launcher commands") {
			t.Fatalf("remedy = %q", result.Remedy)
		}
	})
	t.Run("no registered backend", func(t *testing.T) {
		req := reconcileFixture(t, &reconcileBackend{name: "test", inspect: InspectAbsent})
		req.Session = "demo"
		req.Backends = nil
		req.Preferences = []string{"missing"}
		req.Launcher = LauncherAuto
		result := ReconcileResult{}
		if _, _, _, _, err := chooseReconcileBackend(&req, nil, nil, BindingRecord{}, false, false, false, &result, new(bool)); err != nil {
			t.Fatalf("choose backend: %v", err)
		}
		if result.Evidence != "" || result.Remedy != "Configure a launcher and retry amq launch --session demo." {
			t.Fatalf("result = %+v", result)
		}
	})
	t.Run("dry run keeps the bound launcher detail", func(t *testing.T) {
		req := reconcileFixture(t, &reconcileBackend{name: "test", inspect: InspectAbsent})
		req.Session = "demo"
		req.Backends = map[string]Backend{LauncherTMux: &unavailableLauncherBackend{name: LauncherTMux, reason: "tmux probe refused"}}
		req.Launcher = LauncherAuto
		lease, err := AcquireLease(req.Root, testLaunchNonce)
		if err != nil {
			t.Fatal(err)
		}
		binding := BindingRecord{Version: BindingVersion, Backend: LauncherTMux, HostIdentity: "host:test", InstanceIdentity: "instance:test",
			Profile: "tmux/test/v1", LaunchNonce: testLaunchNonce,
			Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{{Agent: "claude", OpaqueID: "resource:test"}}}}
		if err := WriteBinding(req.Root, lease, binding); err != nil {
			t.Fatal(err)
		}
		if err := lease.Release(); err != nil {
			t.Fatal(err)
		}
		result := ReconcileResult{}
		if err := reconcileDryRunAdmission(req, LaunchJournal{}, false, testLaunchNonce, nil, &result); err != nil {
			t.Fatal(err)
		}
		if result.Detail != "tmux probe refused" || result.Evidence != "tried tmux: tmux probe refused" ||
			result.Remedy != "Start tmux and retry amq launch --session demo." {
			t.Fatalf("result = %+v", result)
		}
	})
	t.Run("explicit", func(t *testing.T) {
		req := reconcileFixture(t, &reconcileBackend{name: "test", inspect: InspectAbsent})
		req.Session = "demo"
		req.Backends[LauncherTMux] = &unavailableLauncherBackend{name: LauncherTMux, reason: "tmux probe refused: test socket unavailable"}
		req.Launcher = LauncherTMux
		result := ReconcileResult{}
		selected, _, _, _, err := chooseReconcileBackend(&req, nil, nil, BindingRecord{}, false, false, false, &result, new(bool))
		if err != nil {
			t.Fatalf("choose backend: %v", err)
		}
		if selected != LauncherTMux || result.Reason != "launcher_not_available" {
			t.Fatalf("selected = %q result = %+v", selected, result)
		}
		want := "tried tmux: tmux probe refused: test socket unavailable"
		if result.Evidence != want || result.Detail != "tmux probe refused: test socket unavailable" {
			t.Fatalf("evidence = %q, detail = %q", result.Evidence, result.Detail)
		}
		if !strings.Contains(result.Remedy, "amq launch --session demo --launcher commands") {
			t.Fatalf("remedy = %q", result.Remedy)
		}
	})
}
