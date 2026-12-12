package sessionguard

import "testing"

func TestInAgentSessionRecognizesHarnessMarkers(t *testing.T) {
	markers := []string{ClaudeSessionEnv, ClaudeHostSessionEnv, ClaudeEnv, ClaudeChildSessionEnv, AIAgentEnv, CodexThreadEnv, PiSessionEnv, ManagedSessionEnv}
	for _, name := range markers {
		t.Run(name, func(t *testing.T) {
			for _, other := range markers {
				t.Setenv(other, "")
			}
			if InAgentSession() {
				t.Fatal("empty harness markers are an agent session")
			}
			t.Setenv(name, "native-session")
			if !InAgentSession() {
				t.Fatalf("%s was not recognized", name)
			}
		})
	}
}
