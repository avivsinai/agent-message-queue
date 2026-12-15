package main

import (
	"encoding/json"
	"testing"
)

// Regression for #2552 review: --json must not turn a recovery refusal into a
// plain stderr string that a machine caller cannot classify.
func TestRecoverJSONRefusalIsStructured(t *testing.T) {
	p := newPrivacySweep(t)
	out, code := p.runInput(t, "", "recover", "--json")
	if code == 0 {
		t.Fatalf("recover without an interrupted publication succeeded: %s", out)
	}
	var refusal struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(out, &refusal); err != nil {
		t.Fatalf("recover --json refusal is not JSON: %v: %s", err, out)
	}
	if refusal.Error != "recovery_refused" || refusal.Reason != "not_interrupted" {
		t.Fatalf("recover --json refusal = %+v, output %s", refusal, out)
	}
}
