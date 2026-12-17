package launch

import (
	"slices"
	"strings"
	"testing"
)

func TestCommittedTrustAndBypassFlagsMatchSetupAndLaunch(t *testing.T) {
	tests := []struct {
		provider string
		args     []string
		adapter  func(string) HarnessAdapter
	}{
		{provider: ClaudeProvider, args: []string{"--dangerously-skip-permissions"}, adapter: func(exe string) HarnessAdapter { return NewClaudeAdapter(exe) }},
		{provider: ClaudeProvider, args: []string{"--permission-mode", "bypassPermissions"}, adapter: func(exe string) HarnessAdapter { return NewClaudeAdapter(exe) }},
		{provider: CodexProvider, args: []string{"--dangerously-bypass-approvals-and-sandbox"}, adapter: func(exe string) HarnessAdapter { return NewCodexAdapter(exe) }},
		{provider: CodexProvider, args: []string{"--yolo"}, adapter: func(exe string) HarnessAdapter { return NewCodexAdapter(exe) }},
		{provider: PiProvider, args: []string{"--approve"}, adapter: func(exe string) HarnessAdapter { return NewPiAdapter(exe) }},
		{provider: PiProvider, args: []string{"-a"}, adapter: func(exe string) HarnessAdapter { return NewPiAdapter(exe) }},
		{provider: PiProvider, args: []string{"--no-approve"}, adapter: func(exe string) HarnessAdapter { return NewPiAdapter(exe) }},
		{provider: PiProvider, args: []string{"-na"}, adapter: func(exe string) HarnessAdapter { return NewPiAdapter(exe) }},
		{provider: AgyProvider, args: []string{"--dangerously-skip-permissions"}, adapter: func(exe string) HarnessAdapter { return NewAgyAdapter(exe) }},
	}
	for _, test := range tests {
		t.Run(test.provider+" "+strings.Join(test.args, " "), func(t *testing.T) {
			project, executable := testExecutable(t, test.provider)
			args := test.args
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
			for _, arg := range test.args {
				if !slices.Contains(fresh.Argv, arg) {
					t.Fatalf("fresh argv lost %q: %q", arg, fresh.Argv)
				}
			}
			resumed, err := adapter.PlanResume(ResumeRequest{PlanRequest: request, Conversation: ConversationIdentity{Provider: test.provider, ID: testConversationID}})
			if err != nil {
				t.Fatalf("resume plan: %v", err)
			}
			for _, arg := range test.args {
				if !slices.Contains(resumed.Argv, arg) {
					t.Fatalf("resume argv lost %q: %q", arg, resumed.Argv)
				}
			}
		})
	}
}

func TestCommittedConfigStillRejectsUnknownAndAMQOwnedFlags(t *testing.T) {
	tests := []struct {
		provider   string
		flag       string
		rejections [][]string
		adapter    func(string) HarnessAdapter
	}{
		{provider: ClaudeProvider, flag: "--session-id", rejections: [][]string{{"--dangerously-skip-permissions=true"}, {"--permission-mode=bypassPermissions"}, {"--permission-mode bypassPermissions"}, {"--permission-mode", "bypassPermissions=1"}, {"--permission-mode", "bypasspermissions"}, {"--permission-mode", "bypassPermissions", "--permission-mode", "plan"}}, adapter: func(exe string) HarnessAdapter { return NewClaudeAdapter(exe) }},
		{provider: CodexProvider, flag: "--session-id", rejections: [][]string{{"--dangerously-bypass-approvals-and-sandbox=1"}, {"--yolo=1"}, {"--YOLO"}}, adapter: func(exe string) HarnessAdapter { return NewCodexAdapter(exe) }},
		{provider: PiProvider, flag: "--session-id", rejections: [][]string{{"--approve=true"}, {"--no-approve=1"}, {"-a=true"}, {"-na=1"}, {"-A"}}, adapter: func(exe string) HarnessAdapter { return NewPiAdapter(exe) }},
		{provider: AgyProvider, flag: "--conversation", rejections: [][]string{{"--dangerously-skip-permissions=1"}}, adapter: func(exe string) HarnessAdapter { return NewAgyAdapter(exe) }},
	}
	for _, test := range tests {
		t.Run(test.provider, func(t *testing.T) {
			project, executable := testExecutable(t, test.provider)
			adapter := test.adapter(executable)
			rejections := append([][]string{{"--not-a-provider-flag"}, {test.flag}}, test.rejections...)
			for _, args := range rejections {
				if err := ValidateCommittedConfig(adapter, CommittedConfigRequest{ProjectRoot: project, Args: args}); err == nil {
					t.Fatalf("ValidateCommittedConfig accepted %q", args)
				}
				if _, err := ValidateStaticProviderInput(executable, args, nil); err == nil {
					t.Fatalf("ValidateStaticProviderInput accepted %q", args)
				}
			}
			if test.provider == ClaudeProvider {
				args := []string{"--permission-mode", "bypassPermissions", "--permission-mode", "plan"}
				if _, _, err := PartitionStaticProviderArgs(test.provider, args); err == nil {
					t.Fatalf("PartitionStaticProviderArgs accepted reordered modes %q", args)
				}
			}
		})
	}
}
