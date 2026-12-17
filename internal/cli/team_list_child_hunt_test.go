package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/team"
)

// Defect hunt R3 #2644: a matching ambient child root is the normal seat case.
func TestHuntTeamListMatchingAmbientChildIsSilent(t *testing.T) {
	base, _ := teamCLIFixture(t, "alpha", team.OriginDeclared)
	child := filepath.Join(base, "alpha")
	if err := os.WriteFile(filepath.Join(base, ".amqrc"), []byte(`{"root":"."}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envRoot, child)
	t.Setenv(envBaseRoot, base)
	t.Setenv(envSession, "alpha")
	rootID, baseID := treeIdentityTokens(child, base)
	t.Setenv(envRootID, rootID)
	t.Setenv(envBaseRootID, baseID)
	_, stderr, err := captureEnvOutput(t, func() error { return Run([]string{"--no-update-check", "team", "list", "--json"}, "test") })
	if err != nil {
		t.Fatalf("matching-child list failed: %v", err)
	}
	if strings.Contains(stderr, "session context mismatch") {
		t.Fatalf("matching ambient child produced a false mismatch warning: %s", stderr)
	}
}
