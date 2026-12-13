package cli

import (
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

func TestManagedPiEnvironmentWithoutPiSessionIDIsAgent(t *testing.T) {
	env := buildCoopExecEnvironment(nil, t.TempDir(), "lead", "pi-session")
	for _, entry := range env {
		if strings.HasPrefix(entry, sessionguard.PiSessionEnv+"=") {
			t.Fatalf("unexpected Pi session marker: %v", env)
		}
	}
	if !sessionguard.InAgentEnvironment(env) {
		t.Fatalf("managed Pi environment is not refused as an agent: %v", env)
	}
}

func TestBuildCoopExecEnvironmentMarksManagedSession(t *testing.T) {
	env := buildCoopExecEnvironment(nil, t.TempDir(), "agy", "session")
	want := sessionguard.ManagedSessionEnv + "=1"
	for _, entry := range env {
		if entry == want {
			return
		}
	}
	t.Fatalf("managed environment lacks %q: %v", want, env)
}
