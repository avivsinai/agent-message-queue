package launch

import (
	"slices"
	"strings"
	"testing"
)

// #2718: setup and launch admitted different provider trust aliases.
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

// #2718: committed approval bypassed the operator's saved Pi denial.
func TestCommittedPiApprovalRequiresOperatorOptIn(t *testing.T) {
	for _, flag := range []string{"--approve", "-a"} {
		t.Run(flag, func(t *testing.T) {
			project, executable := testExecutable(t, PiProvider)
			err := ValidateCommittedConfig(NewPiAdapter(executable), CommittedConfigRequest{ProjectRoot: project, Args: []string{flag}})
			if err == nil || !strings.Contains(err.Error(), flag) || !strings.Contains(err.Error(), "--approve-pi") {
				t.Fatalf("committed approval error = %v, want %s and --approve-pi", err, flag)
			}
		})
	}
}

// #2718: repeated Claude modes could be reordered between setup and launch.
func TestCommittedClaudeRejectsRepeatedPermissionMode(t *testing.T) {
	project, executable := testExecutable(t, ClaudeProvider)
	args := []string{"--permission-mode", "bypassPermissions", "--permission-mode", "plan"}
	if err := ValidateCommittedConfig(NewClaudeAdapter(executable), CommittedConfigRequest{ProjectRoot: project, Args: args}); err == nil {
		t.Fatalf("ValidateCommittedConfig accepted repeated modes %q", args)
	}
	if _, err := ValidateStaticProviderInput(executable, args, nil); err == nil {
		t.Fatalf("ValidateStaticProviderInput accepted repeated modes %q", args)
	}
	if _, _, err := PartitionStaticProviderArgs(ClaudeProvider, args); err == nil {
		t.Fatalf("PartitionStaticProviderArgs accepted repeated modes %q", args)
	}
}
