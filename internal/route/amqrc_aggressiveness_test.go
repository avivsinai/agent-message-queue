package route

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAmqrcDispatchAggressiveness(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		json     string
		want     string
		wantWarn bool
	}{
		{name: "omitted_dispatch", json: `{"root":".agent-mail"}`, want: "aggressive"},
		{name: "omitted_field", json: `{"root":".agent-mail","dispatch":{"lead":"lead"}}`, want: "aggressive"},
		{name: "steady", json: `{"root":".agent-mail","dispatch":{"lead":"lead","aggressiveness":"steady"}}`, want: "steady"},
		{name: "aggressive", json: `{"root":".agent-mail","dispatch":{"lead":"lead","aggressiveness":"aggressive"}}`, want: "aggressive"},
		{name: "max_uppercase", json: `{"root":".agent-mail","dispatch":{"lead":"lead","aggressiveness":" MAX "}}`, want: "max"},
		{name: "invalid_warns_and_falls_back", json: `{"root":".agent-mail","dispatch":{"lead":"lead","aggressiveness":"ludicrous"}}`, want: "aggressive", wantWarn: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, ".amqrc")
			if err := os.WriteFile(path, []byte(tc.json), 0o600); err != nil {
				t.Fatal(err)
			}
			rc, err := (Walker{}).FindAmqrc(dir)
			if err != nil {
				t.Fatalf("FindAmqrc failed on %s: %v", tc.name, err)
			}
			got, warn := rc.DispatchAggressiveness()
			if got != tc.want {
				t.Errorf("DispatchAggressiveness() = %q, want %q", got, tc.want)
			}
			if (warn != "") != tc.wantWarn {
				t.Errorf("warning = %q, wantWarn=%v", warn, tc.wantWarn)
			}
			if tc.wantWarn && !strings.Contains(warn, "ludicrous") {
				t.Errorf("warning %q should mention invalid value", warn)
			}
		})
	}
}
