package route

import (
	"os"
	"path/filepath"
	"testing"
)

// PR #3150: an invalid work limit setting made the whole .amqrc unreadable.
func TestInvalidWIPProfileKeepsAmqrcReadable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, "proj")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".amqrc"), []byte(`{"root":".","dispatch":{"lead":"lead","wip_profile":2}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rc, err := (Walker{}).FindAmqrcForRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if lead, err := rc.DispatchLead(); err != nil || lead != "lead" || string(rc.DispatchWIPProfile()) != "2" {
		t.Fatalf("lead %q, profile %s, err %v", lead, rc.DispatchWIPProfile(), err)
	}
}
