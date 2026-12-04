package bridge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadEnqueueConfigRejectsPermissiveAndUnknownFields(t *testing.T) {
	dir := t.TempDir()
	valid := `{
  "root": "` + dir + `",
  "source_host": "grok-host",
  "source_handle": "codex",
  "allowed_dest_aliases": ["mac/claude"]
}`

	permissive := filepath.Join(dir, "permissive.json")
	if err := os.WriteFile(permissive, []byte(valid), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadEnqueueConfig(permissive); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("permissive config error = %v, want mode refusal", err)
	}

	target := filepath.Join(dir, "target.json")
	if err := os.WriteFile(target, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := LoadEnqueueConfig(link); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink config error = %v, want symlink refusal", err)
	}

	unknown := filepath.Join(dir, "unknown.json")
	if err := os.WriteFile(unknown, []byte(strings.Replace(valid, "\n}", `,"root_override":"/tmp"}`+"\n", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadEnqueueConfig(unknown); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("unknown field error = %v", err)
	}
}
