//go:build darwin

package selfupgrade

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
)

func TestStoredCopyOfMatchesInstalledDigest(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	state := filepath.Join(amqhome.Under(dir), "state", "versions")
	installed := filepath.Join(dir, "amq-board")
	if err := os.WriteFile(installed, []byte("new image"), 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("new image"))
	stored := filepath.Join(state, hex.EncodeToString(sum[:]), "amq-board")
	if err := os.MkdirAll(filepath.Dir(stored), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stored, []byte("new image"), 0o700); err != nil {
		t.Fatal(err)
	}
	matched, err := StoredCopyOf(stored, installed)
	if err != nil || !matched {
		t.Fatalf("stored copy match = %t, %v", matched, err)
	}
	if err := os.WriteFile(installed, []byte("old image"), 0o700); err != nil {
		t.Fatal(err)
	}
	matched, err = StoredCopyOf(stored, installed)
	if err != nil || matched {
		t.Fatalf("different installed image match = %t, %v", matched, err)
	}
}
