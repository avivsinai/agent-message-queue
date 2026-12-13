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
	req := ungatedReconcileFixture(t, backend)
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	assertReconcileGateRefusal(t, result)
	if backend.creates != 0 {
		t.Fatalf("backend Create ran %d times", backend.creates)
	}

	// The same backend reaches Create for an admitted seat.
	req.Config.Agents = []ProjectAgentConfig{{Handle: "claude", Adapter: ClaudeProvider, Command: []string{ClaudeProvider}, ResumePolicy: ResumeEnabled}}
	req.Adapters = map[string]HarnessAdapter{ClaudeProvider: reconcileAdapter{name: ClaudeProvider, mode: AdapterModeMint, available: true}}
	result, err = Reconcile(req)
	if err != nil || result.AggregateCode != 0 || backend.creates != 1 {
		t.Fatalf("admitted launch result = %#v, creates = %d, err = %v", result, backend.creates, err)
	}
}

func TestReconcileRefusesUngatedConsultant(t *testing.T) {
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
	req := ungatedReconcileFixture(t, backend)
	req.Config.Agents = []ProjectAgentConfig{{Handle: "collab-lead", Adapter: ClaudeProvider, Command: []string{ClaudeProvider}, ResumePolicy: ResumeEnabled}}
	req.Config.Consultants = []ProjectConsultantConfig{{N: 1, Program: CodexProvider, Model: "gpt-5"}}
	req.Adapters[ClaudeProvider] = reconcileAdapter{name: ClaudeProvider, mode: AdapterModeMint, available: true}
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.AggregateCode != 6 || result.Reason != "gate_adapter_unavailable" || len(result.Agents) != 1 || result.Agents[0].Handle != "collab-consultant-1" {
		t.Fatalf("result = %#v", result)
	}
	if result.Remedy != gateAdmissionRemedy || backend.creates != 0 {
		t.Fatalf("remedy = %q, backend Create calls = %d", result.Remedy, backend.creates)
	}
}

func TestReconcileGateAdmissionCoversResumeAndReboot(t *testing.T) {
	for _, test := range []struct {
		name   string
		reboot bool
	}{
		{name: "resume only"},
		{name: "reboot preview", reboot: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := ungatedReconcileFixture(t, &reconcileBackend{name: "test", inspect: InspectAbsent})
			req.ResumeOnly = true
			var result ReconcileResult
			var err error
			if test.reboot {
				req.RebootGeneration = testLaunchNonce
				result, err = PreviewReboot(req)
			} else {
				result, err = Reconcile(req)
			}
			if err != nil {
				t.Fatal(err)
			}
			assertReconcileGateRefusal(t, result)
		})
	}
}

func TestGateSeatResolverSharesACPHarnessFacts(t *testing.T) {
	command := []string{filepath.Join(t.TempDir(), "pi"), "agent", "stdio"}
	configured := configuredGateSeats(ProjectConfig{Agents: []ProjectAgentConfig{{Handle: "seat", Adapter: ACPProvider, Command: command}}}, map[string]HarnessAdapter{ACPProvider: NewACPAdapter("amq")})
	prepared := preparedGateSeats([]PrepareParticipant{{Handle: "seat", Runnable: true, Provider: ACPProvider, Executable: command[0]}})
	if len(configured) != 1 || len(prepared) != 1 || configured[0].Harness != "pi" || prepared[0].Harness != configured[0].Harness {
		t.Fatalf("configured = %#v, prepared = %#v", configured, prepared)
	}
}

func ungatedReconcileFixture(t *testing.T, backend Backend) ReconcileRequest {
	t.Helper()
	req := reconcileFixture(t, backend)
	req.Config.Agents = []ProjectAgentConfig{{Handle: "codex", Adapter: CodexProvider, Command: []string{CodexProvider}, ResumePolicy: ResumeEnabled}}
	req.Adapters = map[string]HarnessAdapter{CodexProvider: reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}}
	config := []byte(`{"version":1,"agents":["codex"],"one_way_actions":{"enabled":true}}`)
	if err := os.WriteFile(filepath.Join(req.Root.Base(), "meta", "config.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	return req
}

func assertReconcileGateRefusal(t *testing.T, result ReconcileResult) {
	t.Helper()
	if result.AggregateCode != 6 || result.Reason != "gate_adapter_unavailable" || len(result.Agents) != 1 || result.Agents[0].Handle != "codex" {
		t.Fatalf("result = %#v", result)
	}
	wantRemedy := "use a harness listed by `amq gate status`, or set one_way_actions.enabled=false; see docs/one-way-actions.md"
	if result.Remedy != wantRemedy {
		t.Fatalf("remedy = %q, want %q", result.Remedy, wantRemedy)
	}
}
