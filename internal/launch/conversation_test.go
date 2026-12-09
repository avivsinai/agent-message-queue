package launch

import (
	"os"
	"testing"
)

func TestDeclaredModelValue(t *testing.T) {
	tests := []struct {
		name    string
		command []string
		want    string
	}{
		{name: "no model", command: []string{"pi"}},
		{name: "separate value", command: []string{"pi", "--model", "provider/model:high", "--session-id", "generated"}, want: "provider/model:high"},
		{name: "equals value", command: []string{"claude", "--model=opus"}, want: "opus"},
		{name: "last declaration wins", command: []string{"pi", "--model", "one", "--model=two"}, want: "two"},
		{name: "separator ends provider arguments", command: []string{"pi", "--model", "one", "--", "--model=two"}, want: "one"},
		{name: "missing value", command: []string{"pi", "--model"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := declaredModelValue(test.command); got != test.want {
				t.Fatalf("declaredModelValue(%q) = %q, want %q", test.command, got, test.want)
			}
		})
	}
}

func TestACPLaunchDoesNotInferModel(t *testing.T) {
	facts := launchFactsForDeclaration(ProjectAgentConfig{
		Role: "coder", Adapter: ACPProvider,
		Command: []string{"agent", "--model", "a", "--system-prompt", "--model=not-a-model"},
	})
	if facts == nil || facts.Model != "" || facts.Role != "coder" {
		t.Fatalf("ACP command facts = %+v, want declared role but no model", facts)
	}
}

func TestConversationRoundTripRequiresHandleLock(t *testing.T) {
	dir, root := harnessRoot(t)
	lease := mustAcquireLease(t, root)
	record := ConversationRecord{
		Version: ConversationVersion, Handle: "claude", State: CaptureReady,
		Identity:    ConversationIdentity{Provider: ClaudeProvider, ID: testConversationID},
		LaunchNonce: testLaunchNonce,
		ExecutionEvidence: &ConversationExecutionEvidence{
			Backend: "test", Profile: "test/any/v1", Outcome: OutcomeCreated,
			LaunchNonce: testLaunchNonce, ConversationID: testConversationID,
		},
	}
	if err := WriteConversation(root, lease, record); err == nil {
		t.Fatal("WriteConversation without handle lock succeeded")
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	if err := WriteConversation(root, lease, record); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConversation(root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	if got.Identity != record.Identity || got.LaunchNonce != record.LaunchNonce {
		t.Fatalf("conversation = %#v, want %#v", got, record)
	}
	info, err := os.Stat(ConversationPath(dir, "claude"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("conversation permissions = %04o", info.Mode().Perm())
	}
}
