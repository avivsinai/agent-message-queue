package collect

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/usage"
)

// The auth command carries identity fields the cache must never retain.
// Store the normalized billing kind only, with enough evidence to date it.
func TestNormalizeAuthMethodStoresOnlyAccountKind(t *testing.T) {
	for _, tc := range []struct{ method, kind string }{
		{"claude.ai", usage.KindSubscription},
		{"api_key", usage.KindMetered},
		{"apiKey", usage.KindMetered},
		{"third_party", usage.KindUnknown},
	} {
		data, _ := json.Marshal(map[string]any{"email": "private@example.invalid", "orgName": "private", "orgId": "private-id", "subscriptionType": "pro", "authMethod": tc.method})
		got := normalizeClaudeAuth(data, "/claude-home", usage.Evidence{Source: claudeAuthSource, Contract: claudeAuthContract})
		data, _ = json.Marshal(got)
		for _, forbidden := range []string{"private@", "private-id", "orgName", "email", "orgId"} {
			if strings.Contains(string(data), forbidden) {
				t.Errorf("%s retained %q: %s", tc.method, forbidden, data)
			}
		}
		if len(got.Identities) != 1 || got.Identities[0].Value.Kind != tc.kind {
			t.Errorf("%s normalized to %+v, want %s", tc.method, got.Identities, tc.kind)
		} else {
			plan, _ := got.Identities[0].Value.Plan.Get()
			if plan != "pro" || got.Identities[0].Account.Org != usage.RemoteKey(usage.ProviderClaude, "private-id") {
				t.Errorf("%s permitted identity = %+v", tc.method, got.Identities[0])
			}
			fallback, _ := json.Marshal(map[string]any{"email": "private@example.invalid", "orgName": "private", "storedLoginOrganizationUuid": "stored-id", "authMethod": tc.method})
			elsewhere := normalizeClaudeAuth(fallback, "/claude-home", usage.Evidence{Source: claudeAuthSource, Contract: claudeAuthContract})
			if len(elsewhere.Identities) != 1 || elsewhere.Identities[0].Account.Org != usage.RemoteKey(usage.ProviderClaude, "stored-id") {
				t.Errorf("%s stored organization fallback = %+v", tc.method, elsewhere.Identities)
			}
			if serialized, _ := json.Marshal(elsewhere); strings.Contains(string(serialized), "stored-id") || strings.Contains(string(serialized), "private@") {
				t.Errorf("stored fallback retained raw identity: %s", serialized)
			}
			if got.Identities[0].Account.Remote != "" {
				t.Errorf("auth source fabricated a final account key: %+v", got.Identities[0])
			}
		}
		if got.Identities[0].Value.Type.Presence != usage.Absent {
			t.Errorf("unrequested source identity retained: %+v", got.Identities[0])
		}
	}
}
