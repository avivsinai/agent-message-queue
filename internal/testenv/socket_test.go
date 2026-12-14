package testenv

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/route"
)

func TestShortSocketDirStopsAtFixtureBoundary(t *testing.T) {
	outer := t.TempDir()
	if err := os.WriteFile(filepath.Join(outer, ".amqrc"), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(outer, ".agent-mail"), 0o700); err != nil {
		t.Fatal(err)
	}
	dir := shortSocketDir(t, "sock", outer)
	probe := filepath.Join(dir, "nested")
	if err := os.Mkdir(probe, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := (route.Walker{}).FindAmqrc(probe); !errors.Is(err, route.ErrAmqrcNotFound) {
		t.Fatalf("socket fixture read ancestor config: %v", err)
	}
	if root, found := (route.Walker{}).FindRootInParents(probe, ".agent-mail"); found {
		t.Fatalf("socket fixture found ancestor queue at %s", root)
	}
}
