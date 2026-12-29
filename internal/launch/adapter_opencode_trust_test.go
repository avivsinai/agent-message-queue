package launch

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

type openCodeTrustProbe struct {
	calls [][]string
}

func (p *openCodeTrustProbe) LookPath(file string) (string, error) { return file, nil }

func (p *openCodeTrustProbe) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	p.calls = append(p.calls, append([]string{name}, args...))
	if slices.Equal(args, []string{"--version"}) {
		return []byte("amq-acp 0.313.0\n"), nil
	}
	return []byte(`{"protocol_version":1,"agent_info":{"name":"OpenCode","version":"2.6.7"}}`), nil
}

// Regression for agent-message-queue-lwld: launch planning and dry-run must
// not execute the declared seat command before the owner accepts project trust.
func TestOpenCodeDryRunRunsOnlyCompanionVersionBeforeTrust(t *testing.T) {
	bin := t.TempDir()
	for _, name := range []string{"amq", "amq-acp"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	marker := filepath.Join(t.TempDir(), "pre-trust-marker")
	command := []string{"/bin/sh", "-c", "printf pre-trust > " + marker, "acp"}
	probe := &openCodeTrustProbe{}
	req := reconcileFixture(t, Commands{})
	req.DryRun = true
	req.Config.Agents = []ProjectAgentConfig{{Handle: "coder", Adapter: OpenCodeProvider, Command: command, ResumePolicy: ResumeFresh}}
	req.AMQPath = filepath.Join(bin, "amq")
	adapter := NewOpenCodeAdapter(req.AMQPath, command...)
	adapter.probe = probe
	req.Adapters = map[string]HarnessAdapter{OpenCodeProvider: adapter}

	if _, err := Reconcile(req); err != nil {
		t.Fatal(err)
	}
	for _, call := range probe.calls {
		if slices.Contains(call, "/bin/sh") || slices.Contains(call, "-c") {
			t.Fatalf("pre-trust probe included declared seat command: %q", call)
		}
	}
	resolvedBin, err := filepath.EvalSymlinks(bin)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(resolvedBin, "amq-acp"), "--version"}
	if len(probe.calls) != 1 || !slices.Equal(probe.calls[0], want) {
		t.Fatalf("pre-trust probes = %q; want %q", probe.calls, want)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("declared command created marker before trust: %v", err)
	}
}
