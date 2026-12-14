package gate

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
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
	webhookSecret := testenv.FakeToken("", 7)
	webhook := "https://hooks.slack.com/services/T000/B000/" + webhookSecret
	if got, want := Redact(webhook), "https://hooks.slack.com/***"; got != want {
		t.Fatalf("webhook = %q, want %q", got, want)
	}
	shortSecret := testenv.FakeToken("", 2)
	if got, want := Redact("Authorization: Bearer "+shortSecret), "Authorization: Bearer ***"; got != want {
		t.Fatalf("authorization = %q, want %q", got, want)
	}
	for _, token := range []string{testenv.FakeToken("glpat-", 20), testenv.FakeToken("npm_", 36)} {
		if got := Redact(token); strings.Contains(got, token) {
			t.Errorf("token reached display: %q", got)
		}
	}
}

func TestDisplayToolInputRedactsSecretKeysAndTokenPrefixes(t *testing.T) {
	t.Run("secret keys", func(t *testing.T) {
		secrets := []string{testenv.FakeToken("", 7), testenv.FakeToken("", 8), testenv.FakeToken("", 9)}
		display := DisplayToolInput(json.RawMessage(fmt.Sprintf(`{"auth":{"token":%q},"headers":{"Authorization":%q},"cookie":%q}`,
			secrets[0], "Bearer "+secrets[1], secrets[2])))
		for _, secret := range secrets {
			if strings.Contains(display, secret) {
				t.Fatalf("secret-key display = %q", display)
			}
		}
		if !strings.Contains(display, `"token"`) || !strings.Contains(display, `"Authorization"`) {
			t.Fatalf("secret-key display lost keys = %q", display)
		}
	})
	for _, token := range []string{
		testenv.FakeToken("ghp_", 36),
		testenv.FakeToken("gho_", 36),
		testenv.FakeToken("github_pat_", 36),
		testenv.FakeToken("xoxb-", 12),
		testenv.FakeToken("xoxp-", 12),
		testenv.FakeToken("sk-", 24),
		testenv.FakeToken("AKIA", 16),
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
	secret := testenv.FakeToken("", 20)
	raw := json.RawMessage(fmt.Sprintf(`{"command":%q,"description":%q}`,
		"GH_TOKEN="+secret+" gh pr merge 42 --repo github.com/example/project --match-head-commit "+testPullRequestHead, fmt.Sprintf("use --token=%s", secret)))
	before := string(raw)
	result, err := Decide(Policy{Enabled: true}, Facts{
		Session: "session-1", Harness: "pi", Cwd: "/tmp/project", OwnerChannel: "terminal",
		ToolName: "Bash", ToolInput: raw,
	})
	if err != nil || result.Decision != Ask {
		t.Fatalf("decision = %+v, %v", result, err)
	}
	if strings.Contains(result.DisplayInput, secret) || !strings.Contains(result.DisplayInput, `GH_TOKEN=***`) {
		t.Fatalf("display input exposed a credential: %q", result.DisplayInput)
	}
	if string(raw) != before {
		t.Fatalf("display redaction changed authorization input: %s", raw)
	}
}
