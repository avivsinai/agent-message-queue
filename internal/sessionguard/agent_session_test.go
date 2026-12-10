package sessionguard

import "testing"

func TestInAgentSessionRecognizesHarnessMarkers(t *testing.T) {
	for _, name := range []string{ClaudeSessionEnv, ClaudeHostSessionEnv, CodexThreadEnv, PiSessionEnv} {
		t.Run(name, func(t *testing.T) {
			for _, other := range []string{ClaudeSessionEnv, ClaudeHostSessionEnv, CodexThreadEnv, PiSessionEnv} {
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
