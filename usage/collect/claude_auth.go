// Claude auth collection normalizes Claude Code's bounded auth status output to one
// non-identifying account fact. Raw command output never survives the call.
package collect

import (
	"encoding/json"

	"github.com/avivsinai/agent-message-queue/usage"
)

const (
	claudeAuthSource    = "claude-auth-status"
	claudeAuthContract  = "claude-auth-status-v1"
	maxClaudeAuthOutput = 64 << 10
)

var claudeAuthArgs = []string{"auth", "status", "--json"}

// normalizeClaudeAuth retains only authMethod's normalized kind, a non-personal plan
// label and the hashed organization join key. The transcript reader supplies
// accountUuid and joins both IDs into the final account remote key; no raw
// account or organization identifier is persisted.
func normalizeClaudeAuth(data []byte, home string, ev usage.Evidence) usage.Result {
	acct := usage.Account{Provider: usage.ProviderClaude, Home: home}
	var raw struct {
		AuthMethod       *json.RawMessage `json:"authMethod"`
		OrgID            string           `json:"orgId"`
		StoredOrgID      string           `json:"storedLoginOrganizationUuid"`
		SubscriptionType string           `json:"subscriptionType"`
		PlanTier         string           `json:"planTier"`
	}
	if json.Unmarshal(data, &raw) != nil || raw.AuthMethod == nil {
		return failure(acct, ev)
	}
	var method string
	if json.Unmarshal(*raw.AuthMethod, &method) != nil {
		return failure(acct, ev)
	}
	kind := usage.KindUnknown
	switch method {
	case "claude.ai":
		kind = usage.KindSubscription
	case "api_key", "apiKey", "api_key_helper":
		kind = usage.KindMetered
	}
	id := usage.Identity{Kind: kind, Plan: usage.Field[string]{Presence: usage.Absent}}
	plan := raw.SubscriptionType
	if plan == "" {
		plan = raw.PlanTier
	}
	if plan != "" {
		id.Plan = usage.Some(plan)
	}
	org := raw.OrgID
	if org == "" {
		org = raw.StoredOrgID
	}
	if org != "" {
		acct.Org = usage.RemoteKey(usage.ProviderClaude, org)
	}
	return usage.Result{Identities: []usage.Fact[usage.Identity]{{
		Account: acct, Value: id, Evidence: ev,
	}}}
}

func failure(acct usage.Account, ev usage.Evidence) usage.Result {
	return usage.Result{Failures: []usage.Fact[usage.Failure]{{Account: acct, Value: usage.Failure{Code: usage.FailMalformed, Detail: "auth status did not report authMethod"}, Evidence: ev}}}
}
