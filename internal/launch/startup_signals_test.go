package launch

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func startupSignalPlanFixture(t *testing.T, provider string) (AgentPlan, AgentPlan) {
	t.Helper()
	request := planRequest(t.TempDir(), provider)
	request.InitialInput = &InitialInputRequest{Kind: InitialInputArgument, Value: "bootstrap", SHA256: initialInputDigest("bootstrap")}
	var base AgentPlan
	var err error
	if provider == ClaudeProvider {
		base, err = NewClaudeAdapter("claude").PlanFresh(request)
	} else {
		base, err = NewPiAdapter("pi").PlanFresh(request)
	}
	if err != nil {
		t.Fatal(err)
	}
	conversation := -1
	for _, dynamic := range base.DynamicArgv {
		if dynamic.Kind == DynamicArgConversationID {
			conversation = dynamic.Index
		}
	}
	if conversation < 2 {
		t.Fatalf("base %s plan has no conversation selector: %#v", provider, base)
	}
	insert := conversation - 1
	signaled := base
	signaled.Argv = append([]string(nil), base.Argv[:insert]...)
	kind, flag := DynamicArgClaudeStartupSettings, "--settings"
	if provider == PiProvider {
		kind, flag = DynamicArgPiStartupExtension, "--extension"
	}
	signaled.Argv = append(signaled.Argv, flag, StartupSignalPlaceholder)
	signaled.Argv = append(signaled.Argv, base.Argv[insert:]...)
	signaled.DynamicArgv = slices.Clone(base.DynamicArgv)
	for i := range signaled.DynamicArgv {
		if signaled.DynamicArgv[i].Index >= insert {
			signaled.DynamicArgv[i].Index += 2
		}
	}
	signaled.DynamicArgv = append(signaled.DynamicArgv, DynamicArg{Index: insert + 1, Kind: kind})
	if base.InitialInput != nil {
		initial := *base.InitialInput
		initial.ArgvIndex += 2
		signaled.InitialInput = &initial
	}
	return base, signaled
}

func TestStartupSignalReadersAcceptFutureTickets(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, provider := range []string{ClaudeProvider, PiProvider} {
		t.Run(provider, func(t *testing.T) {
			_, plan := startupSignalPlanFixture(t, provider)
			if err := (Plan{Version: PlanVersion, Agents: []AgentPlan{plan}}).Validate(); err != nil {
				t.Fatalf("plan/Apply reader: %v", err)
			}
			fixture := newExecutionFixture(t)
			kind, flag := DynamicArgClaudeStartupSettings, "--settings"
			if provider == PiProvider {
				kind, flag = DynamicArgPiStartupExtension, "--extension"
			}
			ticket, err := NewExecutionTicket(ExecutionTicketRequest{
				Handle: provider, LaunchNonce: testLaunchNonce, Mode: AdapterModeMint,
				Provider: provider, ConversationID: testLaunchNonce,
				ProjectRoot: fixture.project, SessionRoot: fixture.session, Cwd: fixture.cwd,
				ProviderExecutable: fixture.provider, AMQExecutable: fixture.amq,
				TargetArgv:  []string{fixture.provider, "--model", "future", flag, StartupSignalPlaceholder, "--session-id", testLaunchNonce},
				DynamicArgv: []DynamicArg{{Index: 4, Kind: kind}, {Index: 6, Kind: DynamicArgConversationID}},
				TargetEnv:   map[string]string{"LANG": "C"},
			})
			if err != nil {
				t.Fatalf("managed-exec reader: %v", err)
			}
			lease, err := AcquireLease(fixture.root, testLaunchNonce)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = lease.Release() }()
			if err := lease.LockHandles(provider); err != nil {
				t.Fatal(err)
			}
			if err := WriteExecutionTicket(fixture.root, lease, ticket); err != nil {
				t.Fatal(err)
			}
			loaded, err := LoadExecutionTicket(fixture.root, provider)
			if err != nil {
				t.Fatalf("recovery/board reader: %v", err)
			}
			resolved, err := ResolveExecutionArgv(loaded, []string{"LANG=C"})
			if err != nil {
				t.Fatalf("argv expansion: %v", err)
			}
			path, err := StartupSignalPath(loaded, kind)
			if err != nil || resolved[4] != path || !strings.Contains(path, "startup-signals") {
				t.Fatalf("resolved signal = %q, path = %q, err = %v", resolved[4], path, err)
			}
			committed, err := committedConversationArgs(loaded)
			if err != nil || !reflect.DeepEqual(committed, []string{"--model", "future"}) {
				t.Fatalf("resume/seat-replace reader = %v, %v", committed, err)
			}
		})
	}
}

func TestStartupSignalTrustDigestMatchesPreSignalPlan(t *testing.T) {
	fixture := newExecutionFixture(t)
	for _, provider := range []string{ClaudeProvider, PiProvider} {
		t.Run(provider, func(t *testing.T) {
			base, signaled := startupSignalPlanFixture(t, provider)
			basePlan := Plan{Version: PlanVersion, Agents: []AgentPlan{base}}
			signaledPlan := Plan{Version: PlanVersion, Agents: []AgentPlan{signaled}}
			baseDigest, err := basePlan.SemanticDigest()
			if err != nil {
				t.Fatal(err)
			}
			signaledDigest, err := signaledPlan.SemanticDigest()
			if err != nil || signaledDigest != baseDigest {
				t.Fatalf("semantic digest = %q, want %q, err=%v", signaledDigest, baseDigest, err)
			}
			baseExact, err := ExecutionTrustDigestWithAuthority(basePlan, "collab", fixture.root, "")
			if err != nil {
				t.Fatal(err)
			}
			signaledExact, err := ExecutionTrustDigestWithAuthority(signaledPlan, "collab", fixture.root, "")
			if err != nil || signaledExact != baseExact {
				t.Fatalf("exact trust digest = %q, want %q, err=%v", signaledExact, baseExact, err)
			}
		})
	}
}

func TestStartupSignalTicketRejectsMalformedSlot(t *testing.T) {
	fixture := newExecutionFixture(t)
	ticket, err := NewExecutionTicket(ExecutionTicketRequest{
		Handle: "claude", LaunchNonce: testLaunchNonce, Mode: AdapterModeMint,
		Provider: ClaudeProvider, ConversationID: testLaunchNonce,
		ProjectRoot: fixture.project, SessionRoot: fixture.session, Cwd: fixture.cwd,
		ProviderExecutable: fixture.provider, AMQExecutable: fixture.amq,
		TargetArgv:  []string{fixture.provider, "--settings", StartupSignalPlaceholder, "--session-id", testLaunchNonce},
		DynamicArgv: []DynamicArg{{Index: 2, Kind: DynamicArgClaudeStartupSettings}, {Index: 4, Kind: DynamicArgConversationID}},
		TargetEnv:   map[string]string{"LANG": "C"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		mutate func(*ExecutionTicket)
	}{
		{"placeholder", func(ticket *ExecutionTicket) { ticket.TargetArgv[2] = "resolved-too-early" }},
		{"flag", func(ticket *ExecutionTicket) { ticket.TargetArgv[1] = "--extension" }},
		{"provider", func(ticket *ExecutionTicket) { ticket.Provider = PiProvider }},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := ticket
			candidate.TargetArgv = slices.Clone(ticket.TargetArgv)
			test.mutate(&candidate)
			if err := candidate.Validate(); err == nil {
				t.Fatal("malformed startup signal slot passed validation")
			}
		})
	}
}
