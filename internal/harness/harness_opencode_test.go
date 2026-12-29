package harness

import "testing"

func TestOpenCodeHarnessAndACPInvocation(t *testing.T) {
	facts, ok := ForExecutable("opencode")
	if !ok || facts.Name != OpenCode {
		t.Fatalf("ForExecutable(opencode) = (%+v, %v); want (%q, true)", facts, ok, OpenCode)
	}
	if got := Lookup(OpenCode); got.Name != OpenCode {
		t.Fatalf("Lookup(opencode) = %+v; want %q", got, OpenCode)
	}
	inv := ResolveInvocation("amq-acp", []string{"host", "--", "opencode", "acp"})
	if inv.Harness != OpenCode || inv.Wrapper != acpHost {
		t.Fatalf("ResolveInvocation(amq-acp host -- opencode acp) = %+v; want Harness=%q Wrapper=%q", inv, OpenCode, acpHost)
	}
}
