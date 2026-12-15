package sessionguard

import (
	"slices"
	"testing"
)

func expectedAgentSessionMarkers() []string {
	return []string{
		"CLAUDE_CODE_SESSION_ID",
		"CLAUDE_CODE_HOST_SESSION_ID",
		"CLAUDECODE",
		"CLAUDE_CODE_CHILD_SESSION",
		"AI_AGENT",
		"CODEX_THREAD_ID",
		"AMQ_PI_SESSION_ID",
		"AMQ_MANAGED_SESSION",
	}
}

func TestAgentSessionMarkersExactList(t *testing.T) {
	want := expectedAgentSessionMarkers()
	if got := AgentSessionMarkers(); !slices.Equal(got, want) {
		t.Fatalf("agent markers = %v, want %v", got, want)
	}
}

func TestInAgentSessionRecognizesHarnessMarkers(t *testing.T) {
	markers := expectedAgentSessionMarkers()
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
	for _, name := range expectedAgentSessionMarkers() {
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
