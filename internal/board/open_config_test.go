package board

import (
	"os"
	"path/filepath"
	"testing"
)

// Review finding: malformed, duplicate, and case-variant open settings must
// fail closed with one actionable warning, not any warning or a silent default.
func TestOpenConfigDefaultsOnAndIsUserOwned(t *testing.T) {
	if !DefaultConfig().Open.Enabled {
		t.Fatal("board auto-start is off by default")
	}
	const (
		fixWarning  = "board auto-start is off; fix the user file"
		openWarning = "open must be an object with only a boolean \"enabled\" key; " + fixWarning
	)
	for _, tc := range []struct {
		name, body, projectBody string
		project                 bool
		want                    bool
		wantWarn                bool
		warning                 string
	}{
		{name: "explicit on", body: `{"open":{"enabled":true}}`, want: true},
		{name: "off", body: `{"open":{"enabled":false}}`, want: false},
		{name: "project cannot disable", body: `{"open":{"enabled":false}}`, project: true, want: true, wantWarn: true},
		{name: "boolean open is refused", body: `{"open":false}`, want: false, warning: openWarning},
		{name: "string enabled is refused", body: `{"open":{"enabled":"false"}}`, want: false, warning: openWarning},
		{name: "invalid JSON disables", body: `{"open":`, want: false, warning: "unexpected end of JSON input; " + fixWarning},
		{name: "unknown enabled key disables", body: `{"open":{"enable":false}}`, want: false, warning: openWarning},
		{name: "duplicate open disables", body: `{"open":{"enabled":false},"open":{"enabled":true}}`, want: false, warning: "duplicate \"open\" key; " + fixWarning},
		{name: "duplicate enabled disables", body: `{"open":{"enabled":false,"enabled":true}}`, want: false, warning: "duplicate \"enabled\" key in \"open\"; " + fixWarning},
		{name: "wrong case open disables", body: `{"Open":{"enabled":true}}`, want: false, warning: "key \"Open\" must be \"open\"; " + fixWarning},
		{name: "unknown extra member disables", body: `{"open":{"enabled":true,"x":1}}`, want: false, warning: openWarning},
		{name: "user off wins over project on", body: `{"open":{"enabled":false}}`, projectBody: `{"open":{"enabled":true}}`, want: false, wantWarn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "board.json")
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			var cfg FileConfig
			var warnings []string
			if tc.project {
				cfg, warnings = LoadConfig("", path)
			} else if tc.projectBody != "" {
				projectPath := filepath.Join(t.TempDir(), "board.json")
				if err := os.WriteFile(projectPath, []byte(tc.projectBody), 0o600); err != nil {
					t.Fatal(err)
				}
				cfg, warnings = LoadConfig(path, projectPath)
			} else {
				cfg, warnings = LoadConfig(path, "")
			}
			if cfg.Board.Open.Enabled != tc.want {
				t.Fatalf("open.enabled = %v, warnings = %v; want %v", cfg.Board.Open.Enabled, warnings, tc.want)
			}
			if tc.warning != "" {
				want := path + ": " + tc.warning
				if len(warnings) != 1 || warnings[0] != want {
					t.Fatalf("warnings = %q, want exactly %q", warnings, want)
				}
			} else if (len(warnings) != 0) != tc.wantWarn {
				t.Fatalf("warnings = %v; want warned %v", warnings, tc.wantWarn)
			}
		})
	}
}
