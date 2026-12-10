package gate

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func TestRedactPreservesOrdinaryText(t *testing.T) {
	for _, input := range []string{
		"rm -rf /tmp/projects/disk-cleanup-tool",
		"ask-the-owner-first", "task-management-system", "risk-assessment-doc", "flask-sqlalchemy",
		"basic functionality works", "skeleton", "use sk-learn for this",
		"commit 4b4c203a1f2e3d4c5b6a7980112233445566778899",
		"id 123e4567-e89b-12d3-a456-426614174000",
	} {
		if got := Redact(input); got != input {
			t.Errorf("masked ordinary text: %q -> %q", input, got)
		}
	}
}

func TestRedactPreservesWebhookHostAndAuthorizationLabel(t *testing.T) {
	if got, want := Redact("https://hooks.slack.com/services/T000/B000/SECRET7"), "https://hooks.slack.com/***"; got != want {
		t.Fatalf("webhook = %q, want %q", got, want)
	}
	if got, want := Redact("Authorization: Bearer xy"), "Authorization: Bearer ***"; got != want {
		t.Fatalf("authorization = %q, want %q", got, want)
	}
	for _, token := range []string{"glpat-SECRETtoken1234567890", "npm_SECRETtoken123456789012345678901234567890"} {
		if got := Redact(token); strings.Contains(got, "SECRET") {
			t.Errorf("token reached display: %q", got)
		}
	}
}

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
