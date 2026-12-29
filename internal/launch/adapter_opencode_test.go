package launch

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

type openCodeCheckProbe struct {
	lookPath func(string) (string, error)
	ran      *[][]string
	response string
	err      error
}

func (p openCodeCheckProbe) LookPath(file string) (string, error) {
	if p.lookPath != nil {
		return p.lookPath(file)
	}
	return file, nil
}

func (p openCodeCheckProbe) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	if p.ran != nil {
		call := append([]string{name}, args...)
		*p.ran = append(*p.ran, call)
	}
	if p.err != nil {
		return nil, p.err
	}
	if p.response != "" {
		return []byte(p.response), nil
	}
	out, _ := json.Marshal(map[string]any{
		"protocol_version": 1,
		"agent_info":       map[string]string{"name": "OpenCode", "version": "2.6.7"},
		"load_session":     true,
	})
	return out, nil
}

func TestNormalizeOpenCodeCommand(t *testing.T) {
	cases := []struct {
		in   []string
		want []string
	}{
		{nil, []string{"opencode", "acp"}},
		{[]string{"opencode"}, []string{"opencode", "acp"}},
		{[]string{"opencode", "acp"}, []string{"opencode", "acp"}},
		{[]string{"fury-opencode"}, []string{"fury-opencode", "acp"}},
		{[]string{"fury-agent", "opencode"}, []string{"fury-agent", "opencode", "acp"}},
		{[]string{"fury-agent", "opencode", "acp"}, []string{"fury-agent", "opencode", "acp"}},
		{[]string{"/opt/bin/fury-opencode", "acp", "--log-level", "info"}, []string{"/opt/bin/fury-opencode", "acp", "--log-level", "info"}},
	}
	for _, tc := range cases {
		if got := NormalizeOpenCodeCommand(tc.in); !slices.Equal(got, tc.want) {
			t.Fatalf("NormalizeOpenCodeCommand(%q) = %q; want %q", tc.in, got, tc.want)
		}
	}
}

func TestLaunchPlansOpenCodeSeatAsACPHostWithWakeDisabled(t *testing.T) {
	bin := t.TempDir()
	for _, name := range []string{"amq", "amq-acp", "opencode"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	req := reconcileFixture(t, Commands{})
	opencodeBin := filepath.Join(bin, "opencode")
	req.Config.Agents = []ProjectAgentConfig{{
		Handle:       "coder",
		Adapter:      OpenCodeProvider,
		Command:      []string{opencodeBin},
		ResumePolicy: ResumeFresh,
	}}
	var ran [][]string
	adapter := NewOpenCodeAdapter(filepath.Join(bin, "amq"), opencodeBin)
	adapter.probe = openCodeCheckProbe{ran: &ran}
	req.Adapters = map[string]HarnessAdapter{OpenCodeProvider: adapter}
	req.AMQPath = filepath.Join(bin, "amq")

	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Plan == nil || len(result.Plan.Agents) != 1 || len(result.Commands) != 1 {
		t.Fatalf("result=%#v", result)
	}
	resolvedBin, err := filepath.EvalSymlinks(bin)
	if err != nil {
		t.Fatal(err)
	}
	wantArgv := []string{filepath.Join(resolvedBin, "amq-acp"), "host", "--", filepath.Join(resolvedBin, "opencode"), "acp"}
	plan := result.Plan.Agents[0]
	if !slices.Equal(plan.Argv, wantArgv) {
		t.Fatalf("argv=%q; want %q", plan.Argv, wantArgv)
	}
	if plan.AdapterMode != AdapterModeUnsupported || plan.Execution == nil || plan.Execution.WakeMode != "disabled" || plan.Execution.AuditReason != acpNoWakeReason {
		t.Fatalf("plan=%#v execution=%#v", plan, plan.Execution)
	}
	if len(ran) == 0 || !slices.Equal(ran[0], []string{filepath.Join(resolvedBin, "amq-acp"), "host", "--check", "--", filepath.Join(resolvedBin, "opencode"), "acp"}) {
		t.Fatalf("probe calls=%q; want --check matching planned invocation", ran)
	}

	ticket, err := LoadExecutionTicket(req.Root, "coder")
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := PrepareExecution(req.Root, "coder", ticket.LaunchNonce, ExecutionEnvelope{
		Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable, ProviderExecutable: ticket.TargetArgv[0],
		TargetArgv: ticket.TargetArgv, Execution: plan.Execution,
	})
	if err != nil || prepared.State != ExecutionAcknowledged {
		t.Fatalf("prepare execution=%#v, %v; want acknowledged", prepared, err)
	}
}

// Regression for #3066: OpenCode exists ONLY behind a wrapper (no standalone
// `opencode` executable on PATH). Both capability detection and launch must
// preserve the wrapper argv prefix and agree on the invocation.
func TestOpenCodeWrapperOnlyExecutableDetectionAndLaunchAgree(t *testing.T) {
	bin := t.TempDir()
	for _, name := range []string{"amq", "amq-acp", "fury-agent"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Strip PATH so no standalone `opencode` binary can ever be found.
	t.Setenv("PATH", bin)

	wrapper := filepath.Join(bin, "fury-agent")
	var ran [][]string
	adapter := NewOpenCodeAdapter(filepath.Join(bin, "amq"), wrapper, "opencode", "acp")
	adapter.probe = openCodeCheckProbe{
		ran: &ran,
		lookPath: func(file string) (string, error) {
			if file == "opencode" {
				return "", os.ErrNotExist
			}
			return file, nil
		},
	}

	// Standalone detection (as in setup) succeeds through the wrapper alone.
	caps := adapter.Capabilities(context.Background())
	if !caps.Available || !caps.Fresh || caps.Provider != OpenCodeProvider || caps.ProviderVersion != "2.6.7" {
		t.Fatalf("Capabilities() = %#v; want Available=true Fresh=true Version=2.6.7", caps)
	}

	// Full reconcile / launch preserves the exact same wrapper prefix.
	req := reconcileFixture(t, Commands{})
	req.Config.Agents = []ProjectAgentConfig{{
		Handle:       "gpu-worker",
		Adapter:      OpenCodeProvider,
		Command:      []string{wrapper, "opencode", "acp"},
		ResumePolicy: ResumeFresh,
	}}
	req.Adapters = map[string]HarnessAdapter{OpenCodeProvider: adapter}
	req.AMQPath = filepath.Join(bin, "amq")

	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Plan == nil || len(result.Plan.Agents) != 1 {
		t.Fatalf("result=%#v", result)
	}
	resolvedBin, err := filepath.EvalSymlinks(bin)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(resolvedBin, "amq-acp"), "host", "--", filepath.Join(resolvedBin, "fury-agent"), "opencode", "acp"}
	if got := result.Plan.Agents[0].Argv; !slices.Equal(got, want) {
		t.Fatalf("planned argv = %q; want %q", got, want)
	}
	wantCheck := []string{filepath.Join(resolvedBin, "amq-acp"), "host", "--check", "--", filepath.Join(resolvedBin, "fury-agent"), "opencode", "acp"}
	if !slices.Equal(ran[len(ran)-1], wantCheck) {
		t.Fatalf("reconcile probe = %q; want %q", ran[len(ran)-1], wantCheck)
	}
}

func TestOpenCodeMultipleSeatsWithDistinctWrappersProbeAndPlanEach(t *testing.T) {
	bin := t.TempDir()
	for _, name := range []string{"amq", "amq-acp", "wrapper-a", "wrapper-b"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	req := reconcileFixture(t, Commands{})
	wrapperA := filepath.Join(bin, "wrapper-a")
	wrapperB := filepath.Join(bin, "wrapper-b")
	req.Config.Agents = []ProjectAgentConfig{
		{Handle: "seat-a", Adapter: OpenCodeProvider, Command: []string{wrapperA, "opencode"}, ResumePolicy: ResumeFresh},
		{Handle: "seat-b", Adapter: OpenCodeProvider, Command: []string{wrapperB, "acp"}, ResumePolicy: ResumeFresh},
	}
	var ran [][]string
	adapter := NewOpenCodeAdapter(filepath.Join(bin, "amq"))
	adapter.probe = openCodeCheckProbe{ran: &ran}
	req.Adapters = map[string]HarnessAdapter{OpenCodeProvider: adapter}
	req.AMQPath = filepath.Join(bin, "amq")

	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Plan == nil || len(result.Plan.Agents) != 2 {
		t.Fatalf("result=%#v", result)
	}
	resolvedBin, err := filepath.EvalSymlinks(bin)
	if err != nil {
		t.Fatal(err)
	}
	wantA := []string{filepath.Join(resolvedBin, "amq-acp"), "host", "--", filepath.Join(resolvedBin, "wrapper-a"), "opencode", "acp"}
	wantB := []string{filepath.Join(resolvedBin, "amq-acp"), "host", "--", filepath.Join(resolvedBin, "wrapper-b"), "acp"}
	if !slices.Equal(result.Plan.Agents[0].Argv, wantA) {
		t.Fatalf("seat-a argv = %q; want %q", result.Plan.Agents[0].Argv, wantA)
	}
	if !slices.Equal(result.Plan.Agents[1].Argv, wantB) {
		t.Fatalf("seat-b argv = %q; want %q", result.Plan.Agents[1].Argv, wantB)
	}
	if len(ran) != 2 || !slices.Contains(ran[0], filepath.Join(resolvedBin, "wrapper-a")) || !slices.Contains(ran[1], filepath.Join(resolvedBin, "wrapper-b")) {
		t.Fatalf("expected distinct probes per seat, got %q", ran)
	}
}

func TestOpenCodeNeverProbesProjectContainedCompanionOrWrapper(t *testing.T) {
	t.Run("project-contained companion", func(t *testing.T) {
		bin := t.TempDir()
		for _, name := range []string{"amq", "opencode"} {
			if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		req := reconcileFixture(t, Commands{})
		contained := filepath.Join(req.ProjectRoot, "bin", "amq-acp")
		if err := os.MkdirAll(filepath.Dir(contained), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(contained, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		var ran [][]string
		adapter := NewOpenCodeAdapter(filepath.Join(bin, "amq"), filepath.Join(bin, "opencode"))
		adapter.probe = openCodeCheckProbe{
			ran:      &ran,
			lookPath: func(string) (string, error) { return contained, nil },
		}
		req.Config.Agents = []ProjectAgentConfig{{Handle: "coder", Adapter: OpenCodeProvider, Command: []string{filepath.Join(bin, "opencode"), "acp"}, ResumePolicy: ResumeFresh}}
		req.Adapters = map[string]HarnessAdapter{OpenCodeProvider: adapter}
		req.AMQPath = filepath.Join(bin, "amq")

		result, err := Reconcile(req)
		if err != nil {
			t.Fatal(err)
		}
		if len(ran) != 0 {
			t.Fatalf("probed project-contained companion: %q", ran)
		}
		if result.Plan != nil && len(result.Plan.Agents) != 0 {
			t.Fatalf("planned seat with project-contained companion: %#v", result.Plan)
		}
	})

	t.Run("project-contained wrapper", func(t *testing.T) {
		bin := t.TempDir()
		for _, name := range []string{"amq", "amq-acp"} {
			if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		req := reconcileFixture(t, Commands{})
		containedWrapper := filepath.Join(req.ProjectRoot, "scripts", "fury-opencode")
		if err := os.MkdirAll(filepath.Dir(containedWrapper), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(containedWrapper, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		var ran [][]string
		adapter := NewOpenCodeAdapter(filepath.Join(bin, "amq"), containedWrapper, "acp")
		adapter.probe = openCodeCheckProbe{ran: &ran}
		req.Config.Agents = []ProjectAgentConfig{{Handle: "coder", Adapter: OpenCodeProvider, Command: []string{containedWrapper, "acp"}, ResumePolicy: ResumeFresh}}
		req.Adapters = map[string]HarnessAdapter{OpenCodeProvider: adapter}
		req.AMQPath = filepath.Join(bin, "amq")

		result, err := Reconcile(req)
		if err != nil {
			t.Fatal(err)
		}
		if len(ran) != 0 {
			t.Fatalf("probed project-contained wrapper: %q", ran)
		}
		if result.Plan != nil && len(result.Plan.Agents) != 0 {
			t.Fatalf("planned seat with project-contained wrapper: %#v", result.Plan)
		}
	})
}

func TestOpenCodeRefusesUnsupportedProtocolResumeEnabledAndExtraWrapper(t *testing.T) {
	t.Run("unsupported protocol version", func(t *testing.T) {
		bin := t.TempDir()
		for _, name := range []string{"amq", "amq-acp", "opencode"} {
			if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		adapter := NewOpenCodeAdapter(filepath.Join(bin, "amq"), filepath.Join(bin, "opencode"))
		adapter.probe = openCodeCheckProbe{response: `{"protocol_version":2,"agent_info":{"name":"OpenCode","version":"2.6.7"}}`}
		caps := adapter.Capabilities(context.Background())
		if caps.Available || caps.Reason != "acp_protocol_unsupported" {
			t.Fatalf("Capabilities() = %#v; want unavailable acp_protocol_unsupported", caps)
		}
	})

	t.Run("resume_enabled refused", func(t *testing.T) {
		cfg := ProjectConfig{
			Schema: ProjectConfigSchema, DefaultSession: "collab",
			Agents: []ProjectAgentConfig{{Handle: "coder", Adapter: OpenCodeProvider, Command: []string{"opencode", "acp"}, ResumePolicy: ResumeEnabled}},
		}
		if err := cfg.Validate(); err == nil {
			t.Fatal("expected resume_policy=enabled to be refused for opencode")
		}
	})

	t.Run("extra wrapper field refused", func(t *testing.T) {
		cfg := ProjectConfig{
			Schema: ProjectConfigSchema, DefaultSession: "collab",
			Agents: []ProjectAgentConfig{{
				Handle: "coder", Adapter: OpenCodeProvider, Command: []string{"opencode", "acp"},
				ResumePolicy: ResumeFresh, Wrapper: &Wrapper{Executable: "env"},
			}},
		}
		if err := cfg.Validate(); err == nil {
			t.Fatal("expected extra wrapper field to be refused for opencode")
		}
	})
}
