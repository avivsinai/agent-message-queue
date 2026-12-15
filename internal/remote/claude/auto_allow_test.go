package claude

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testAutoAllowRule = "Running Bash with exactly `go test` in the example project is allowed: the owner approved this exact action."

func writeAutoAllowFixture(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAutoModeSettingsPathRefusesRelativeConfig(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join("repository", ".claude"))
	if _, err := AutoModeSettingsPath(t.TempDir()); err == nil {
		t.Fatal("relative config directory was accepted")
	}
}

func TestEnsureAutoAllowPreservesOtherBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	original := "{\n  \"model\":  \"keep-me\",\n  \"autoMode\": {\n    \"allow\": [\"$defaults\"],\n    \"soft_deny\": [\"Never do that\"]\n  },\n  \"env\": {\"A\":\"B\"}\n}"
	writeAutoAllowFixture(t, path, original)
	added, err := EnsureAutoAllow(path, testAutoAllowRule, nil)
	if err != nil || !added {
		t.Fatalf("added=%v err=%v", added, err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(original, "\"$defaults\"", "\"$defaults\", "+strconvQuote(testAutoAllowRule), 1)
	if string(got) != want {
		t.Fatalf("settings changed beyond insertion\nwant: %q\n got: %q", want, got)
	}
	status, err := VerifyAutoAllow(path, testAutoAllowRule)
	if err != nil || !status.Present || status.ClassifyAllShell {
		t.Fatalf("status = %+v, %v", status, err)
	}
	// Existing lists keep their ownership and defaults unchanged on a retry.
	before := append([]byte(nil), got...)
	added, err = EnsureAutoAllow(path, testAutoAllowRule, nil)
	if err != nil || added {
		t.Fatalf("retry added=%v err=%v", added, err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("idempotent ensure rewrote settings")
	}
}

func TestEnsureAutoAllowCreatesListWithDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	writeAutoAllowFixture(t, path, `{"model":"keep","autoMode":{"environment":["$defaults"]}}`)
	if _, err := EnsureAutoAllow(path, testAutoAllowRule, nil); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	text := string(data)
	if !strings.Contains(text, `"model":"keep"`) || !strings.Contains(text, `"allow": ["$defaults", `+strconvQuote(testAutoAllowRule)+`]`) {
		t.Fatalf("new allow list = %s", data)
	}
}

func TestAutoAllowSymlinkUsesSameTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.json")
	path := filepath.Join(dir, "settings.json")
	writeAutoAllowFixture(t, target, `{"autoMode":{"allow":[]}}`)
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := EnsureAutoAllow(path, testAutoAllowRule, nil); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("settings link was replaced: %v %v", info, err)
	}
	status, err := VerifyAutoAllow(path, testAutoAllowRule)
	if err != nil || !status.Present {
		t.Fatalf("target rule = %+v, %v", status, err)
	}
}

func TestEnsureAutoAllowRetriesExternalWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	writeAutoAllowFixture(t, path, `{"model":"before","autoMode":{"allow":[]}}`)
	calls := 0
	beforeRecheck := func() error {
		calls++
		if calls == 1 {
			return os.WriteFile(path, []byte(`{"model":"external","autoMode":{"allow":[]}}`), 0o600)
		}
		return nil
	}
	if _, err := ensureAutoAllow(path, testAutoAllowRule, nil, beforeRecheck); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `"model":"external"`) || !strings.Contains(string(data), testAutoAllowRule) {
		t.Fatalf("external update was lost: %s", data)
	}
	if calls < 2 {
		t.Fatalf("no compare retry: %d", calls)
	}
}

func TestAutoAllowInvalidSettingsRefusesWithoutWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	original := []byte(`{"model":"keep","autoMode":{"allow":[]},}`)
	writeAutoAllowFixture(t, path, string(original))
	if _, err := EnsureAutoAllow(path, testAutoAllowRule, nil); err == nil {
		t.Fatal("invalid settings were accepted")
	}
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, original) {
		t.Fatal("invalid settings changed")
	}
}

func TestRemoveAutoAllowRemovesOnlyExactOwnedRule(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	lookalike := testAutoAllowRule + " Later owner text."
	writeAutoAllowFixture(t, path, `{"model":"keep","autoMode":{"allow":["$defaults",`+strconvQuote(lookalike)+`,`+strconvQuote(testAutoAllowRule)+`]},"env":{"A":"B"}}`)
	removed, err := RemoveAutoAllow(path, testAutoAllowRule)
	if err != nil || !removed {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), lookalike) || strings.Contains(string(data), strconvQuote(testAutoAllowRule)+`]`) {
		t.Fatalf("wrong rule removed: %s", data)
	}
	status, err := VerifyAutoAllow(path, testAutoAllowRule)
	if err != nil || status.Present {
		t.Fatalf("removed rule still present: %+v, %v", status, err)
	}
}

func TestVerifyAutoAllowReportsClassifyAllShell(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	writeAutoAllowFixture(t, path, `{"autoMode":{"classifyAllShell":true,"allow":[`+strconvQuote(testAutoAllowRule)+`]}}`)
	status, err := VerifyAutoAllow(path, testAutoAllowRule)
	if err != nil || !status.Present || !status.ClassifyAllShell {
		t.Fatalf("status = %+v, %v", status, err)
	}
}

func strconvQuote(text string) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, r := range text {
		if r == '"' || r == '\\' {
			out.WriteByte('\\')
		}
		out.WriteRune(r)
	}
	out.WriteByte('"')
	return out.String()
}
