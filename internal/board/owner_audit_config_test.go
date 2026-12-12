package board

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOwnerAuditConfigDefaultsAndLimits(t *testing.T) {
	for _, tc := range []struct {
		name     string
		body     string
		enabled  bool
		maximum  int
		warnings bool
	}{
		{name: "default off", body: `{}`, maximum: 5},
		{name: "opt in with default cap", body: `{"owner_audit":{"enabled":true}}`, enabled: true, maximum: 5},
		{name: "maximum cap", body: `{"owner_audit":{"enabled":true,"max_findings":10}}`, enabled: true, maximum: 10},
		{name: "zero cap refused", body: `{"owner_audit":{"enabled":true,"max_findings":0}}`, maximum: 5, warnings: true},
		{name: "above maximum refused", body: `{"owner_audit":{"enabled":true,"max_findings":11}}`, maximum: 5, warnings: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "board.json")
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, warnings := LoadConfig(path, "")
			if cfg.Board.OwnerAudit.Enabled != tc.enabled || cfg.Board.OwnerAudit.MaxFindings != tc.maximum {
				t.Fatalf("owner audit = %+v, want enabled=%v max=%d", cfg.Board.OwnerAudit, tc.enabled, tc.maximum)
			}
			if (len(warnings) > 0) != tc.warnings {
				t.Fatalf("warnings = %v, want warning=%v", warnings, tc.warnings)
			}
		})
	}
}

func TestProjectConfigCannotEnableOwnerAudit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.json")
	if err := os.WriteFile(path, []byte(`{"owner_audit":{"enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings := LoadConfig("", path)
	if cfg.Board.OwnerAudit.Enabled || cfg.Board.OwnerAudit.MaxFindings != 5 || len(warnings) == 0 {
		t.Fatalf("project owner audit = %+v, warnings=%v", cfg.Board.OwnerAudit, warnings)
	}
}
