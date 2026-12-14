package testenv

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/route"
)

func TestShortSocketDirStopsAtFixtureBoundary(t *testing.T) {
	parent := ShortSocketDir(t, "sock-parent")
	if err := os.WriteFile(filepath.Join(parent, ".amqrc"), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(parent, ".agent-mail"), 0o700); err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	homeConfig := filepath.Join(home, ".amqrc")
	if err := os.WriteFile(homeConfig, []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(homeConfig) })

	dir := shortSocketDir(t, "sock", parent)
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
	boundary, found := (route.Walker{}).GitBoundary(probe)
	if !found || !route.SameCleanPath(boundary, filepath.Dir(dir)) {
		t.Fatalf("socket Git boundary = %q, %v; want %q", boundary, found, filepath.Dir(dir))
	}
}

func TestShortSocketDirPathBudget(t *testing.T) {
	const remoteSocketSuffixMax = 73
	dir := ShortSocketDir(t, "amqcxn")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if privatePathWithin(home, dir) {
		t.Fatalf("socket dir %q is inside the test home %q", dir, home)
	}
	if filepath.Base(dir) != "s" {
		t.Fatalf("socket dir = %q, want <short>/s", dir)
	}
	bytes := len(dir) + remoteSocketSuffixMax
	if runtime.GOOS == "windows" && bytes > 108 {
		t.Fatalf("Windows socket path = %d bytes, want <= 108", bytes)
	}
	if bytes > 104 {
		t.Fatalf("worst socket path = %d bytes, want <= 104", bytes)
	}
	t.Logf("socket root = %d bytes; worst socket path = %d bytes", len(dir), bytes)
}
