package thread

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// SessionRoots lists only the canonical sessions, sorted by name, with
// absolute paths, and ProjectRoots puts the base root first.
func TestSessionRootsListsCanonicalSessionsSortedAndAbsolute(t *testing.T) {
	t.Chdir(t.TempDir())
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	base := "mail" // relative, so the paths must be made absolute
	for _, session := range []string{"zeta", "alpha", "Legacy.Name"} {
		root := filepath.Join(base, session)
		if err := fsq.EnsureRootDirs(root); err != nil {
			t.Fatal(err)
		}
		if err := fsq.EnsureAgentDirs(root, "builder"); err != nil {
			t.Fatal(err)
		}
	}
	// A folder with no agents folder is not a session.
	if err := os.MkdirAll(filepath.Join(base, "notes"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A link to a session is never listed as one; Windows may not allow links.
	if err := os.Symlink(filepath.Join(wd, base, "alpha"), filepath.Join(base, "linked")); err != nil && runtime.GOOS != "windows" {
		t.Fatal(err)
	}

	sessions, err := SessionRoots(base)
	if err != nil {
		t.Fatal(err)
	}
	want := []ScanRoot{
		{Session: "alpha", Root: filepath.Join(wd, base, "alpha")},
		{Session: "zeta", Root: filepath.Join(wd, base, "zeta")},
	}
	if !reflect.DeepEqual(sessions, want) {
		t.Fatalf("SessionRoots = %+v, want %+v", sessions, want)
	}
	project, err := ProjectRoots(base)
	if err != nil {
		t.Fatal(err)
	}
	if want = append([]ScanRoot{{Root: base}}, want...); !reflect.DeepEqual(project, want) {
		t.Fatalf("ProjectRoots = %+v, want %+v", project, want)
	}
}
