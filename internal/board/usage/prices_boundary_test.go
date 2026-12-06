package usage

import "testing"

// Regression (agent-message-queue-szmf): a new model family name such as
// claude-opus-5-50 must not match a shorter peer like claude-opus-5-5 by
// bare string prefix; pricing that does so silently down-bills the newer
// family. Boundary is exact match or a delimiter (-, @, :, ., /).
func TestLookupRefusesBarePrefixAcrossModelFamily(t *testing.T) {
	p := Prices{Models: []Price{
		{Match: "claude-opus-5-5", Rates: Rates{Input: 1}},
		{Match: "claude-haiku-5-5", Rates: Rates{Input: 1}},
	}}
	for _, tc := range []struct {
		name, model string
		want        bool
	}{
		{"exact match", "claude-opus-5-5", true},
		{"dated variant keeps dash", "claude-opus-5-5-2026-12-01", true},
		{"at boundary", "claude-opus-5-5@v2", true},
		{"colon boundary", "claude-opus-5-5:beta", true},
		{"dot boundary", "claude-opus-5-5.beta", true},
		{"slash boundary", "claude-opus-5-5/region", true},
		{"new family longer digit", "claude-opus-5-50", false},
		{"unrelated model", "claude-fable-5-2", false},
		{"empty model refuses", "", false},
		{"bare letter next char", "claude-opus-5-5b", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := p.lookup(tc.model)
			if ok != tc.want {
				t.Errorf("lookup(%q) ok = %v, want %v", tc.model, ok, tc.want)
			}
		})
	}
}
