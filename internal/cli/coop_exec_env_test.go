package cli

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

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
