//go:build windows

package gate

import (
	"path/filepath"
	"testing"
)

// Git Bash slash handling: forward slashes must not hide a deletion parent.
func TestDeletionResolutionTargetUsesGitBashSlashes(t *testing.T) {
	cwd := `C:\wt\nested`
	key, logical, physical, leaf := DeletionResolutionTarget(cwd, "../../x")
	if key == cwd || logical != `C:\` || physical == cwd || leaf != "x" {
		t.Fatalf("deletion target = key %q, logical %q, physical %q, leaf %q", key, logical, physical, leaf)
	}
	_, linkLogical, linkPhysical, _ := DeletionResolutionTarget(cwd, "link/x")
	want := filepath.Join(cwd, "link")
	if linkLogical != want || linkPhysical != want {
		t.Fatalf("link parent = logical %q, physical %q; want %q", linkLogical, linkPhysical, want)
	}
}
