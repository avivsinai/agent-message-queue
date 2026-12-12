package launch

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLaunchGateAdmission(t *testing.T) {
	tests := []struct {
		name        string
		harness     string
		policy      string
		wantRefusal bool
		wantWarning string
	}{
		{name: "supported harness with policy enabled", harness: "claude", policy: `{"enabled":true}`},
		{name: "supported pi harness with policy enabled", harness: "pi", policy: `{"enabled":true}`},
		{name: "ungated harness warns by default", harness: "codex", wantWarning: `launch seat "seat" uses ungated harness "codex"`},
		{name: "ungated harness is refused when enabled", harness: "codex", policy: `{"enabled":true}`, wantRefusal: true},
		{name: "harness without a status row is refused when enabled", harness: "cursor", policy: `{"enabled":true}`, wantRefusal: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir, root := harnessRoot(t)
			config := `{"version":1,"agents":["claude","codex"]}`
			if test.policy != "" {
				config = `{"version":1,"agents":["claude","codex"],"one_way_actions":` + test.policy + `}`
			}
			if err := os.WriteFile(filepath.Join(dir, "meta", "config.json"), []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}
			var warnings bytes.Buffer
			err := admitLaunchGates(root, []gateSeat{{Handle: "seat", Harness: test.harness}}, &warnings)
			var admissionErr *gateAdmissionError
			if errors.As(err, &admissionErr) != test.wantRefusal {
				t.Fatalf("error = %v, want refusal %t", err, test.wantRefusal)
			}
			if test.wantRefusal && !strings.Contains(err.Error(), "one_way_actions.enabled") {
				t.Fatalf("refusal does not name the policy: %v", err)
			}
			if test.wantWarning != "" && !strings.Contains(warnings.String(), test.wantWarning) {
				t.Fatalf("warning = %q, want substring %q", warnings.String(), test.wantWarning)
			}
			if test.wantWarning == "" && warnings.Len() != 0 {
				t.Fatalf("unexpected warning: %q", warnings.String())
			}
		})
	}
}

func TestLaunchGateAdmissionFailsClosedOnUnreadablePolicy(t *testing.T) {
	dir, root := harnessRoot(t)
	if err := os.WriteFile(filepath.Join(dir, "meta", "config.json"), []byte("not JSON"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := admitLaunchGates(root, []gateSeat{{Handle: "seat", Harness: "claude"}}, nil); err == nil || !strings.Contains(err.Error(), "read launch gate policy") {
		t.Fatalf("invalid policy error = %v", err)
	}
}

func TestReconcileRefusesUngatedSeatBeforeBackendCreation(t *testing.T) {
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.Config.Agents = []ProjectAgentConfig{{Handle: "codex", Adapter: CodexProvider, Command: []string{CodexProvider}, ResumePolicy: ResumeEnabled}}
	req.Adapters = map[string]HarnessAdapter{CodexProvider: reconcileAdapter{name: CodexProvider, available: true}}
	config := []byte(`{"version":1,"agents":["codex"],"one_way_actions":{"enabled":true}}`)
	if err := os.WriteFile(filepath.Join(req.Root.Base(), "meta", "config.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.AggregateCode != 6 || result.Reason != "gate_adapter_unavailable" || len(result.Agents) != 1 || result.Agents[0].Handle != "codex" {
		t.Fatalf("result = %#v", result)
	}
	if backend.creates != 0 {
		t.Fatalf("backend Create ran %d times", backend.creates)
	}
}
