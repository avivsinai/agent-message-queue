package gate

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func TestDisplayToolInputRedactsSecretKeysAndTokenPrefixes(t *testing.T) {
	t.Run("secret keys", func(t *testing.T) {
		display := DisplayToolInput(json.RawMessage(`{"auth":{"token":"SECRET4"},"headers":{"Authorization":"Bearer SECRET3"},"cookie":"SECRET5"}`))
		if strings.Contains(display, "SECRET") || !strings.Contains(display, `"token"`) || !strings.Contains(display, `"Authorization"`) {
			t.Fatalf("secret-key display = %q", display)
		}
	})
	for _, token := range []string{
		"ghp_SECRET5abcdefghijklmnopqrstuvwxyz0123",
		"gho_SECRET5abcdefghijklmnopqrstuvwxyz0123",
		"github_pat_SECRET5abcdefghijklmnopqrstuvwxyz0123",
		"xoxb-1234-SECRET9",
		"xoxp-1234-SECRET9",
		"sk-SECRET10abcdefghijklmnop",
		"AKIAABCDEFGHIJKLMNOP",
	} {
		t.Run(token, func(t *testing.T) {
			display := DisplayToolInput(json.RawMessage(`{"text":` + strconv.Quote(token) + `}`))
			if strings.Contains(display, token) {
				t.Fatalf("bare token reached display input: %q", display)
			}
		})
	}
}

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
