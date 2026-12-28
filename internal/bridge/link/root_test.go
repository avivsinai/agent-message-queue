//go:build darwin || linux

package link

import (
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/route"
)

// A link setup run with AM_BASE_ROOT pointing at a child recorded project
// scope for the child and offered to list its entire subtree.
func TestPhysicalSessionKeepsItsScopeWithAStaleBaseHint(t *testing.T) {
	base := t.TempDir()
	session := filepath.Join(base, "pair")
	for _, path := range []string{base, session} {
		if err := fsq.EnsureRootDirs(path); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(route.EnvBaseRoot, session)
	root, err := Resolve(session)
	if err != nil {
		t.Fatal(err)
	}
	if root.Scope.Session() != "pair" || root.Base != filepath.Dir(root.Path) {
		t.Fatalf("got session %q under %q, want pair under its physical parent", root.Scope.Session(), root.Base)
	}
}
