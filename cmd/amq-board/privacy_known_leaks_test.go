package main

// knownPrivacyLeaks is a shrink-only ratchet. Each exact face, field,
// and planted class names its follow-up. Fixing a leak requires deleting its entry.
const knownPrivacyLeakEntries = 21

var knownPrivacyLeaks = []knownPrivacyLeak{
	{face: "root_and_views/flow/json", field: "$.cards[].actions[].argv[]", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "root_and_views/flow/json", field: "$.cards[].actions[].command", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "root_and_views/history/json", field: "$.historical[].actions[].argv[]", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "root_and_views/history/json", field: "$.historical[].actions[].command", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "root_and_views/history/text", field: "field:Action.Command", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "root_and_views/next/json", field: "$.cards[].actions[].argv[]", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "root_and_views/next/json", field: "$.cards[].actions[].command", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "root_and_views/next/text", field: "field:Action.Command", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "root_and_views/root/html", field: "field:Action.Command", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "root_and_views/root/json", field: "$.columns[].cards[].actions[].argv[]", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "root_and_views/root/json", field: "$.columns[].cards[].actions[].command", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "root_and_views/root/json", field: "$.historical[].actions[].argv[]", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "root_and_views/root/json", field: "$.historical[].actions[].command", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "selected_cards/task-json", field: "$.task.actions[].argv[]", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "selected_cards/task-json", field: "$.task.actions[].command", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "selected_cards/task-text", field: "field:Action.Command", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "served_routes/#00", field: "field:Action.Command", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "served_routes/model.json", field: "$.columns[].cards[].actions[].argv[]", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "served_routes/model.json", field: "$.columns[].cards[].actions[].command", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "served_routes/model.json", field: "$.historical[].actions[].argv[]", class: "project-dir", followUp: privacyFollowArgvRoot},
	{face: "served_routes/model.json", field: "$.historical[].actions[].command", class: "project-dir", followUp: privacyFollowArgvRoot},
}
