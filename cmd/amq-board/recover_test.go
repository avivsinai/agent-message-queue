package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Regression for #2552 review: --json must not turn a recovery refusal into a
// plain stderr string that a machine caller cannot classify.
func TestRecoverDryRunApplyAndReadback(t *testing.T) {
	p := newPrivacySweep(t)
	marker := []byte("durability uncertain\n")
	markerPath := filepath.Join(p.store.Dir, "write-pending")
	if err := os.WriteFile(markerPath, marker, 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := p.runInput(t, "", "recover", "--json")
	if code != 0 {
		t.Fatalf("recover dry run exited %d: %s", code, out)
	}
	var plan struct {
		Apply         bool   `json:"apply"`
		JournalAction string `json:"journal_action"`
	}
	if err := json.Unmarshal(out, &plan); err != nil || plan.Apply || plan.JournalAction != "keep" {
		t.Fatalf("recover dry-run plan = %+v, %v: %s", plan, err, out)
	}
	if got, err := os.ReadFile(markerPath); err != nil || string(got) != string(marker) {
		t.Fatalf("dry run changed marker: %q, %v", got, err)
	}
	out, code = p.runInput(t, "", "recover", "--yes", "--json")
	if code != 0 {
		t.Fatalf("recover apply exited %d: %s", code, out)
	}
	if err := json.Unmarshal(out, &plan); err != nil || !plan.Apply {
		t.Fatalf("recover apply plan = %+v, %v: %s", plan, err, out)
	}
	if _, err := os.Lstat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("recovery left marker: %v", err)
	}
	if _, err := p.store.Read(); err != nil {
		t.Fatalf("recovered store is unreadable: %v", err)
	}
	out, code = p.runInput(t, "", "recover", "--json")
	if code == 0 {
		t.Fatalf("second recovery succeeded: %s", out)
	}
	var refusal struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(out, &refusal); err != nil || refusal.Error != "recovery_refused" || refusal.Reason != "not_interrupted" {
		t.Fatalf("second recovery refusal = %+v, %v: %s", refusal, err, out)
	}
}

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
