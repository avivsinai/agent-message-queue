//go:build darwin || linux

package linkipc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Review found that a bindings file that disappeared withdrew every binding
// without a word.
func TestLostBindingsFileIsNamedOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".amq", linkDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, bindingsName)
	if err := os.WriteFile(path, []byte(`{"version":1,"pairs":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var said []string
	r, err := OpenRegistry("", func(err error) { said = append(said, err.Error()) })
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	r.Reload()
	r.Reload()
	if len(said) != 1 || !strings.Contains(said[0], bindingsName) {
		t.Fatalf("warnings: %q", said)
	}
}
