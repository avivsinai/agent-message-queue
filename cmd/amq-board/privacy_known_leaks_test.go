package main

// knownPrivacyLeaks is a shrink-only ratchet. Each exact face, field,
// and planted class names its follow-up. Fixing a leak requires deleting its entry.
const knownPrivacyLeakEntries = 16

var knownPrivacyLeaks = []knownPrivacyLeak{
	{face: "root_and_views/root/json", field: "$.sources[].coverage.detail", class: "actual-home", followUp: privacyFollowClaudeGap},
	{face: "root_and_views/root/json", field: "$.sources[].coverage.detail", class: "unbound-list", followUp: privacyFollowClaudeGap},
	{face: "root_and_views/sources/json", field: "$.sources[].coverage.detail", class: "actual-home", followUp: privacyFollowClaudeGap},
	{face: "root_and_views/sources/json", field: "$.sources[].coverage.detail", class: "unbound-list", followUp: privacyFollowClaudeGap},
	{face: "root_and_views/sources/text", field: "field:ClaudeListCoverage.Detail", class: "actual-home", followUp: privacyFollowClaudeGap},
	{face: "root_and_views/sources/text", field: "field:ClaudeListCoverage.Detail", class: "unbound-list", followUp: privacyFollowClaudeGap},
	{face: "root_and_views/root/html", field: "field:Action.Command", class: "actual-home", followUp: privacyFollowClaudeGap},
	{face: "root_and_views/root/html", field: "field:Action.Command", class: "unbound-list", followUp: privacyFollowClaudeGap},
	{face: "root_and_views/root/html", field: "field:ClaudeListCoverage.Detail", class: "actual-home", followUp: privacyFollowClaudeGap},
	{face: "root_and_views/root/html", field: "field:ClaudeListCoverage.Detail", class: "unbound-list", followUp: privacyFollowClaudeGap},
	{face: "served_routes/#00", field: "field:Action.Command", class: "actual-home", followUp: privacyFollowClaudeGap},
	{face: "served_routes/#00", field: "field:Action.Command", class: "unbound-list", followUp: privacyFollowClaudeGap},
	{face: "served_routes/#00", field: "field:ClaudeListCoverage.Detail", class: "actual-home", followUp: privacyFollowClaudeGap},
	{face: "served_routes/#00", field: "field:ClaudeListCoverage.Detail", class: "unbound-list", followUp: privacyFollowClaudeGap},
	{face: "served_routes/model.json", field: "$.sources[].coverage.detail", class: "actual-home", followUp: privacyFollowClaudeGap},
	{face: "served_routes/model.json", field: "$.sources[].coverage.detail", class: "unbound-list", followUp: privacyFollowClaudeGap},
}
