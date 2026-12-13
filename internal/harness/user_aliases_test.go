package harness

import (
	"os"
	"path/filepath"
	"testing"
)

// Bead agent-message-queue-20rf (F5): a configured alias must resolve on every
// platform, including Windows, where UserAliases previously returned nil, nil
// and silently ignored the file. This test runs on the Windows CI job.
func TestUserAliasesResolvesConfiguredAlias(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	// On Windows os.UserHomeDir prefers USERPROFILE over HOME.
	t.Setenv("USERPROFILE", home)
	amqDir := filepath.Join(home, ".amq")
	if err := os.MkdirAll(amqDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// "my-helper" is a non-reserved basename the user maps to the pi harness.
	doc := `{"aliases":{"my-helper":"pi"}}`
	if err := os.WriteFile(filepath.Join(amqDir, "harnesses.json"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	aliases, err := UserAliases()
	if err != nil {
		t.Fatalf("UserAliases: %v", err)
	}
	if got := aliases["my-helper"]; got != Pi {
		t.Fatalf("alias my-helper = %q, want %q (aliases=%v)", got, Pi, aliases)
	}
}

// Bead agent-message-queue-20rf (F5): an absent file is not an error on any
// platform; it contributes no aliases.
func TestUserAliasesAbsentFileIsEmpty(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	aliases, err := UserAliases()
	if err != nil {
		t.Fatalf("UserAliases with no file: %v", err)
	}
	if len(aliases) != 0 {
		t.Fatalf("aliases = %v, want empty", aliases)
	}
}
