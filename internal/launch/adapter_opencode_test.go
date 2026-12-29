package launch

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	if slices.Equal(args, []string{"--version"}) {
		return []byte("0.313.0\n"), nil
	}
	out, _ := json.Marshal(map[string]any{
		"protocol_version": 1,
		"agent_info":       map[string]string{"name": "OpenCode", "version": "2.6.7"},
		"load_session":     true,
	})
	return out, nil
}

func TestOpenCodeCommandValidation(t *testing.T) {
	if got := DefaultOpenCodeCommand(); !slices.Equal(got, []string{"opencode", "acp"}) {
		t.Fatalf("default command = %q", got)
	}
	for _, command := range [][]string{
		nil,
		{"opencode"},
		{"opencode", "--port", "0"},
	} {
		if err := validateOpenCodeCommand(command); err == nil || !strings.Contains(err.Error(), "missing the acp subcommand") {
			t.Fatalf("validateOpenCodeCommand(%q) = %v; want missing acp refusal", command, err)
		}
	}
	for _, command := range [][]string{{"opencode", "acp"}, {"opencode", "acp", "--port", "0"}, {"wrapper", "--profile", "other", "opencode", "acp"}} {
		if err := validateOpenCodeCommand(command); err != nil {
			t.Fatalf("validateOpenCodeCommand(%q): %v", command, err)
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
		Command:      []string{opencodeBin, "acp"},
		ResumePolicy: ResumeFresh,
	}}
	var ran [][]string
	adapter := NewOpenCodeAdapter(filepath.Join(bin, "amq"), opencodeBin, "acp")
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
	if len(ran) != 1 || !slices.Equal(ran[0], []string{filepath.Join(resolvedBin, "amq-acp"), "--version"}) {
		t.Fatalf("probe calls=%q; want only amq-acp --version before trust", ran)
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
	for _, name := range []string{"amq", "amq-acp", "agent-wrapper"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Strip PATH so no standalone `opencode` binary can ever be found.
	t.Setenv("PATH", bin)

	wrapper := filepath.Join(bin, "agent-wrapper")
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

	// Detection resolves the wrapper without requiring or executing a standalone
	// opencode binary. The companion is validated before its version probe.
	if err := adapter.prepareCompanion(t.TempDir(), filepath.Join(bin, "amq")); err != nil {
		t.Fatal(err)
	}
	caps := adapter.Capabilities(context.Background())
	if !caps.Available || !caps.Fresh || caps.Provider != OpenCodeProvider || caps.ProviderVersion != "0.313.0" {
		t.Fatalf("Capabilities() = %#v; want Available=true Fresh=true companion version", caps)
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
	want := []string{filepath.Join(resolvedBin, "amq-acp"), "host", "--", filepath.Join(resolvedBin, "agent-wrapper"), "opencode", "acp"}
	if got := result.Plan.Agents[0].Argv; !slices.Equal(got, want) {
		t.Fatalf("planned argv = %q; want %q", got, want)
	}
	wantCheck := []string{filepath.Join(resolvedBin, "amq-acp"), "--version"}
	if len(ran) == 0 || !slices.Equal(ran[len(ran)-1], wantCheck) {
		t.Fatalf("reconcile probes = %q; want last probe %q", ran, wantCheck)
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
		{Handle: "seat-a", Adapter: OpenCodeProvider, Command: []string{wrapperA, "opencode", "acp"}, ResumePolicy: ResumeFresh},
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
	wantProbe := []string{filepath.Join(resolvedBin, "amq-acp"), "--version"}
	if len(ran) != 2 || !slices.Equal(ran[0], wantProbe) || !slices.Equal(ran[1], wantProbe) {
		t.Fatalf("expected one companion version probe per seat, got %q", ran)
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
		adapter := NewOpenCodeAdapter(filepath.Join(bin, "amq"), filepath.Join(bin, "opencode"), "acp")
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
		containedWrapper := filepath.Join(req.ProjectRoot, "scripts", "opencode-wrapper")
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

	t.Run("setup project-contained default executable", func(t *testing.T) {
		bin := t.TempDir()
		for _, name := range []string{"amq", "amq-acp"} {
			if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		project := t.TempDir()
		contained := filepath.Join(project, "bin", "opencode")
		if err := os.MkdirAll(filepath.Dir(contained), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(contained, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		var ran [][]string
		t.Setenv("PATH", filepath.Dir(contained))
		adapter := NewOpenCodeAdapter(filepath.Join(bin, "amq"))
		adapter.probe = openCodeCheckProbe{ran: &ran}
		caps := adapter.SetupCapabilities(context.Background(), project)
		if caps.Available || caps.Reason == "" || len(ran) != 0 {
			t.Fatalf("SetupCapabilities() = %#v, probes=%q; want contained refusal without execution", caps, ran)
		}
	})
}

func TestOpenCodeSetupVersionAndConfigRefusals(t *testing.T) {
	t.Run("setup version probe", func(t *testing.T) {
		bin := t.TempDir()
		for _, name := range []string{"amq", "amq-acp", "opencode"} {
			if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", bin)
		var ran [][]string
		adapter := NewOpenCodeAdapter(filepath.Join(bin, "amq"))
		adapter.probe = openCodeCheckProbe{ran: &ran, response: "2.6.7\n"}
		caps := adapter.SetupCapabilities(context.Background(), t.TempDir())
		if !caps.Available || caps.ProviderVersion != "2.6.7" {
			t.Fatalf("SetupCapabilities() = %#v; want available OpenCode version", caps)
		}
		if len(ran) != 1 || ran[0][0] != caps.Executable || !slices.Equal(ran[0][1:], []string{"--version"}) {
			t.Fatalf("setup probes = %q; want only <opencode> --version", ran)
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
