package gate

import "strings"

// HarnessStatus reports the pre-tool seam through which a harness can load
// the action gate. Adapter support does not prove that a harness installed
// its hook; it reports whether AMQ has an adapter for that harness.
type HarnessStatus struct {
	Harness string `json:"harness"`
	Seam    string `json:"pre_tool_seam,omitempty"`
	Adapter bool   `json:"adapter"`
	Reason  string `json:"reason,omitempty"`
}

// HarnessStatuses is the single adapter-support table used by gate status and
// launch admission.
func HarnessStatuses() []HarnessStatus {
	return []HarnessStatus{
		{Harness: "claude", Seam: "PreToolUse", Adapter: true},
		{Harness: "pi", Seam: "tool_call", Adapter: true},
		{Harness: "codex", Reason: "AMQ installs no pre-tool hook: Codex does not support ask and would run the call; ungated"},
		{Harness: "agy", Reason: "no pre-tool hook; ungated"},
	}
}

// StatusForHarness resolves one row case-insensitively. Unknown harnesses have
// no adapter fact and are left to the caller's fail-closed policy.
func StatusForHarness(name string) (HarnessStatus, bool) {
	for _, row := range HarnessStatuses() {
		if row.Harness == strings.ToLower(name) {
			return row, true
		}
	}
	return HarnessStatus{}, false
}
