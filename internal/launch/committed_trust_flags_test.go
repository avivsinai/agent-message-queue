package launch

import (
	"slices"
	"testing"
)

func TestCommittedTrustAndBypassFlagsMatchSetupAndLaunch(t *testing.T) {
	tests := []struct {
		provider string
		flag     string
		adapter  func(string) HarnessAdapter
	}{
		{provider: ClaudeProvider, flag: "--dangerously-skip-permissions", adapter: func(exe string) HarnessAdapter { return NewClaudeAdapter(exe) }},
		{provider: CodexProvider, flag: "--dangerously-bypass-approvals-and-sandbox", adapter: func(exe string) HarnessAdapter { return NewCodexAdapter(exe) }},
		{provider: PiProvider, flag: "--approve", adapter: func(exe string) HarnessAdapter { return NewPiAdapter(exe) }},
		{provider: PiProvider, flag: "--no-approve", adapter: func(exe string) HarnessAdapter { return NewPiAdapter(exe) }},
		{provider: AgyProvider, flag: "--dangerously-skip-permissions", adapter: func(exe string) HarnessAdapter { return NewAgyAdapter(exe) }},
	}
	for _, test := range tests {
		t.Run(test.provider+" "+test.flag, func(t *testing.T) {
			project, executable := testExecutable(t, test.provider)
			args := []string{test.flag}
			provider, err := ValidateStaticProviderInput(executable, args, nil)
			if err != nil {
				t.Fatalf("launch static input: %v", err)
			}
			committed, bypass, err := PartitionStaticProviderArgs(provider, args)
			if err != nil {
				t.Fatal(err)
			}
			adapter := test.adapter(executable)
			if err := ValidateCommittedConfig(adapter, CommittedConfigRequest{ProjectRoot: project, Args: args}); err != nil {
				t.Fatalf("setup committed config rejected launch-approved flag: %v", err)
			}
			request := planRequest(project, test.provider)
			request.CommittedArgs, request.BypassArgs = committed, bypass
			fresh, err := adapter.PlanFresh(request)
			if err != nil {
				t.Fatalf("fresh plan: %v", err)
			}
			if !slices.Contains(fresh.Argv, test.flag) {
				t.Fatalf("fresh argv lost %q: %q", test.flag, fresh.Argv)
			}
			resumed, err := adapter.PlanResume(ResumeRequest{PlanRequest: request, Conversation: ConversationIdentity{Provider: test.provider, ID: testConversationID}})
			if err != nil {
				t.Fatalf("resume plan: %v", err)
			}
			if !slices.Contains(resumed.Argv, test.flag) {
				t.Fatalf("resume argv lost %q: %q", test.flag, resumed.Argv)
			}
		})
	}
}

func TestCommittedConfigStillRejectsUnknownAndAMQOwnedFlags(t *testing.T) {
	tests := []struct {
		provider string
		flag     string
		adapter  func(string) HarnessAdapter
	}{
		{provider: ClaudeProvider, flag: "--session-id", adapter: func(exe string) HarnessAdapter { return NewClaudeAdapter(exe) }},
		{provider: CodexProvider, flag: "--session-id", adapter: func(exe string) HarnessAdapter { return NewCodexAdapter(exe) }},
		{provider: PiProvider, flag: "--session-id", adapter: func(exe string) HarnessAdapter { return NewPiAdapter(exe) }},
		{provider: AgyProvider, flag: "--conversation", adapter: func(exe string) HarnessAdapter { return NewAgyAdapter(exe) }},
	}
	for _, test := range tests {
		t.Run(test.provider, func(t *testing.T) {
			project, executable := testExecutable(t, test.provider)
			adapter := test.adapter(executable)
			for _, flag := range []string{"--not-a-provider-flag", test.flag} {
				if err := ValidateCommittedConfig(adapter, CommittedConfigRequest{ProjectRoot: project, Args: []string{flag}}); err == nil {
					t.Fatalf("ValidateCommittedConfig accepted %q", flag)
				}
			}
		})
	}
}
