package cli

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestManagedInvocationCarriesDeclaredLaunchIdentity(t *testing.T) {
	facts := &agentidentity.LaunchFacts{Role: "coder", Model: "provider/model:high"}
	invocation := managedInvocation(launch.ExecutionTicket{Provider: launch.PiProvider, Cwd: "/work/team", Launch: facts})
	if invocation.Harness != "pi" || invocation.Launch == nil {
		t.Fatalf("managed invocation = %+v", invocation)
	}
	if invocation.Launch.Role != "coder" || invocation.Launch.Cwd != "/work/team" || invocation.Launch.Model != "provider/model:high" {
		t.Fatalf("launch identity = %+v", invocation.Launch)
	}
	plain := managedInvocation(launch.ExecutionTicket{Provider: launch.PiProvider, Cwd: "/work/plain"})
	if plain.Launch == nil || plain.Launch.Cwd != "/work/plain" || plain.Launch.Role != "" || plain.Launch.Model != "" {
		t.Fatalf("plain managed seat launch facts = %+v, want only cwd", plain.Launch)
	}
	if empty := managedInvocation(launch.ExecutionTicket{}); empty.Launch != nil {
		t.Fatalf("empty managed invocation facts = %+v, want no launch object", empty.Launch)
	}
}
