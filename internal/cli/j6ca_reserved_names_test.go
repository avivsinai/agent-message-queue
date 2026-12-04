package cli

import (
	"path/filepath"
	"strings"
	"testing"
)

// Regression (agent-message-queue-j6ca): the base root's own directory names
// must not be accepted as a new session name: a courier bridge directory or an
// extensions directory would otherwise gain agents/ and become a session
// shadowing the courier/extension state.
func TestSessionCreateRefusesBaseOwnedNames(t *testing.T) {
	for _, name := range []string{"agents", "meta", "bridge", "extensions"} {
		t.Run(name, func(t *testing.T) {
			base := makeSessionBase(t)
			writeKnownAgentsConfig(t, base, []string{"claude", "codex"})
			err := runSessionCreate([]string{"--root", base, "--json", name})
			if err == nil || !strings.Contains(err.Error(), "is reserved") || GetExitCode(err) != 2 {
				t.Fatalf("err = %v (exit %d), want usage exit 2 naming is reserved", err, GetExitCode(err))
			}
			if _, statErr := filepath.Glob(filepath.Join(base, name, "agents")); statErr == nil {
				entries, _ := filepath.Glob(filepath.Join(base, name, "agents"))
				if len(entries) > 0 {
					t.Fatalf("agents/ was created inside the reserved directory %q", name)
				}
			}
		})
	}
}
