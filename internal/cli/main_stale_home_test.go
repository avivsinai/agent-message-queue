package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Review/owner finding: a killed or timed-out cli test run never reaches its
// cleanup, so its isolated home stayed in the real home until removed by hand.
func TestRemoveStaleIsolatedHomesDeletesOnlyOldSiblingsWithPrefix(t *testing.T) {
	parent := t.TempDir()
	stale := filepath.Join(parent, ".amq-cli-test-home-stale")
	fresh := filepath.Join(parent, ".amq-cli-test-home-fresh")
	other := filepath.Join(parent, ".amq-cli-test-home-x-sibling")
	unrelated := filepath.Join(parent, "unrelated")
	for _, dir := range []string{stale, fresh, other, unrelated} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(stale, past, past); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, ".amq-cli-test-home-link")
	if err := os.Symlink(stale, link); err != nil {
		t.Skipf("create symlink fixture: %v", err)
	}
	removeStaleIsolatedHomes(parent)
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale isolated home still present: %v", err)
	}
	for _, keep := range []string{fresh, unrelated, link} {
		if _, err := os.Lstat(keep); err != nil {
			t.Fatalf("removed %s: %v", keep, err)
		}
	}
}
