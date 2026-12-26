package route

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The Windows row is agent-message-queue-36ky: no two paths were the same
// folder there, so commands refused the correct folder.
func TestTreeRelationUsesPhysicalIdentity(t *testing.T) {
	parent := t.TempDir()
	realRoot := filepath.Join(parent, "queue")
	other := filepath.Join(parent, "other")
	for _, dir := range []string{realRoot, other} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// A symbolic link needs a privilege on Windows; another spelling does not.
	alias := filepath.Join(parent, "QUEUE")
	if runtime.GOOS != "windows" {
		alias = filepath.Join(parent, "alias")
		if err := os.Symlink(realRoot, alias); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name, path string
		want       TreeRelation
	}{
		{"the same folder under a second name", alias, TreeRelationSame},
		{"another folder", other, TreeRelationDifferent},
		{"a missing folder", filepath.Join(parent, "missing"), TreeRelationUnknown},
	} {
		if got := (Walker{}).RelateTrees(realRoot, tc.path); got != tc.want {
			t.Errorf("%s: RelateTrees = %v, want %v", tc.name, got, tc.want)
		}
		if got := (Walker{}).SameTreeIdentity(realRoot, tc.path); got != (tc.want == TreeRelationSame) {
			t.Errorf("%s: SameTreeIdentity = %v", tc.name, got)
		}
	}
}
