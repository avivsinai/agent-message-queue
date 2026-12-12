package gate

import "testing"

func TestPermissionModeAuditAndTerminalEligibility(t *testing.T) {
	for _, test := range []struct {
		input, canonical string
		asks             bool
	}{
		{input: "", canonical: "missing"},
		{input: "future", canonical: "unknown"},
		{input: "default", canonical: "default", asks: true},
		{input: "acceptEdits", canonical: "acceptEdits", asks: true},
		{input: "dontAsk", canonical: "dontAsk"},
		{input: "bypassPermissions", canonical: "bypassPermissions"},
		{input: "plan", canonical: "plan"},
	} {
		if got := CanonicalPermissionMode(test.input); got != test.canonical || !ValidPermissionMode(got) {
			t.Errorf("CanonicalPermissionMode(%q) = %q", test.input, got)
		}
		if got := PermissionModeAsks(test.input); got != test.asks {
			t.Errorf("PermissionModeAsks(%q) = %t", test.input, got)
		}
	}
}
