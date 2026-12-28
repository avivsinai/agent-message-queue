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
		{input: "auto", canonical: "auto", asks: true},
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

func TestPermissionModeExternal(t *testing.T) {
	for _, test := range []struct {
		mode     string
		external bool
	}{
		{mode: "default"},
		{mode: "acceptEdits"},
		{mode: "dontAsk", external: true},
		{mode: "bypassPermissions", external: true},
		{mode: "plan"},
		{mode: "auto"},
		{mode: "manual"},
		{mode: "missing"},
		{mode: "unknown"},
		{mode: ""},
		{mode: "future"},
	} {
		if got := PermissionModeExternal(test.mode); got != test.external {
			t.Errorf("PermissionModeExternal(%q) = %t, want %t", test.mode, got, test.external)
		}
	}
}
