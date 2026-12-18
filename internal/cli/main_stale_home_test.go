package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Review finding: a killed or timed-out cli test run never reached its
// cleanup, so its isolated home stayed in the real home until removed by hand.
func TestRemoveStaleIsolatedHomesDeletesOnlyOldSiblingsWithPrefix(t *testing.T) {
	parent := t.TempDir()
	stale := filepath.Join(parent, ".amq-cli-test-home-stale")
	fresh := filepath.Join(parent, ".amq-cli-test-home-fresh")
	unrelated := filepath.Join(parent, "unrelated")
	for _, dir := range []string{stale, fresh, unrelated} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(stale, past, past); err != nil {
		t.Fatal(err)
	}
	removeStaleIsolatedHomes(parent)
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale isolated home still present: %v", err)
	}
	for _, keep := range []string{fresh, unrelated} {
		if _, err := os.Lstat(keep); err != nil {
			t.Fatalf("removed %s: %v", keep, err)
		}
	}
}
