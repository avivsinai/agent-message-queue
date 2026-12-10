package gate

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDisplayToolInputRedactsSecretsWithoutChangingRawInput(t *testing.T) {
	raw := json.RawMessage(`{"command":"GH_TOKEN=fixture-pi-secret gh pr merge 42","description":"use --token=fixture-pi-secret"}`)
	before := string(raw)
	result, err := Decide(Policy{Enabled: true}, Facts{
		Session: "session-1", Harness: "pi", Cwd: "/tmp/project", OwnerChannel: "terminal",
		ToolName: "Bash", ToolInput: raw,
	})
	if err != nil || result.Decision != Ask {
		t.Fatalf("decision = %+v, %v", result, err)
	}
	if strings.Contains(result.DisplayInput, "fixture-pi-secret") || !strings.Contains(result.DisplayInput, `GH_TOKEN=***`) {
		t.Fatalf("display input exposed a credential: %q", result.DisplayInput)
	}
	if string(raw) != before {
		t.Fatalf("display redaction changed authorization input: %s", raw)
	}
}
