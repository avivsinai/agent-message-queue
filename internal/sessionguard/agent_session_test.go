package sessionguard

import "testing"

func TestInAgentSessionRecognizesHarnessMarkers(t *testing.T) {
	markers := AgentSessionMarkers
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

func TestInAgentEnvironmentRecognizesHarnessMarkers(t *testing.T) {
	for _, name := range AgentSessionMarkers {
		t.Run(name, func(t *testing.T) {
			if !InAgentEnvironment([]string{name + "=native-session"}) {
				t.Fatalf("%s was not recognized in an explicit environment", name)
			}
			if InAgentEnvironment([]string{name + "=native-session", name + "="}) {
				t.Fatalf("%s did not use the last environment value", name)
			}
		})
	}
}
