package claude

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	amqlock "github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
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

func ensureAutoAllowForTest(t *testing.T, path, rule string, before func(bool) error) (bool, error) {
	t.Helper()
	final, via, err := autoModeSettingsLocation(path)
	if err != nil {
		return false, err
	}
	return EnsureAutoAllowAt(final, via, nil, rule, before)
}

func verifyAutoAllowForTest(t *testing.T, path, rule string) (AutoAllowStatus, error) {
	t.Helper()
	final, via, err := autoModeSettingsLocation(path)
	if err != nil {
		return AutoAllowStatus{}, err
	}
	return VerifyAutoAllowAt(final, via, nil, rule)
}

func removeAutoAllowForTest(t *testing.T, path, rule string) (bool, error) {
	t.Helper()
	final, via, err := autoModeSettingsLocation(path)
	if err != nil {
		return false, err
	}
	return CommitAutoAllowForgetAt(final, via, nil, rule, func() (bool, error) { return true, nil }, nil)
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
	added, err := ensureAutoAllowForTest(t, path, testAutoAllowRule, nil)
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
	status, err := verifyAutoAllowForTest(t, path, testAutoAllowRule)
	if err != nil || !status.Present {
		t.Fatalf("status = %+v, %v", status, err)
	}
	// Existing lists keep their ownership and defaults unchanged on a retry.
	before := append([]byte(nil), got...)
	added, err = ensureAutoAllowForTest(t, path, testAutoAllowRule, nil)
	if err != nil || added {
		t.Fatalf("retry added=%v err=%v", added, err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("idempotent ensure rewrote settings")
	}
}

func TestEnsureAutoAllowKeepsCommittedIdentityAfterUnlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	writeAutoAllowFixture(t, path, `{}`)
	identity, err := permlearn.AutoAllowSettingsIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(SetAutoAllowAfterUnlockForTest(func() {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := fsq.WriteFileAtomicFollowLinks(filepath.Dir(path), filepath.Base(path), data, 0o600); err != nil {
			t.Error(err)
		}
	}))
	if _, err := EnsureAutoAllowAt(path, "", &identity, testAutoAllowRule, nil); err != nil {
		t.Fatal(err)
	}
	current, err := permlearn.AutoAllowSettingsIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	if identity == current {
		t.Fatalf("consent identity followed an external replacement: committed=%+v current=%+v", identity, current)
	}
}

func TestEnsureAutoAllowCreatesListWithDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	writeAutoAllowFixture(t, path, `{"model":"keep","autoMode":{"environment":["$defaults"]}}`)
	if _, err := ensureAutoAllowForTest(t, path, testAutoAllowRule, nil); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	text := string(data)
	if !strings.Contains(text, `"model":"keep"`) || !strings.Contains(text, `"allow": ["$defaults", `+strconvQuote(testAutoAllowRule)+`]`) {
		t.Fatalf("new allow list = %s", data)
	}
}

func TestEnsureAutoAllowNeverSetsOrChangesDefaultMode(t *testing.T) {
	// Regression: creep-audit S1.1 — autoMode.allow writes may only add allow
	// rules and must never introduce or alter defaultMode / permissions.defaultMode.
	cases := []struct {
		name      string
		initial   string
		wantSub   []string
		forbidSub []string
	}{
		{
			name:      "empty settings stay without defaultMode",
			initial:   `{}`,
			wantSub:   []string{`"autoMode": {"allow": ["$defaults", ` + strconvQuote(testAutoAllowRule) + `]}`},
			forbidSub: []string{`"defaultMode"`, `"permissions"`},
		},
		{
			name:    "existing permissions.defaultMode stays intact",
			initial: "{\n  \"permissions\": {\n    \"defaultMode\": \"bypassPermissions\"\n  }\n}",
			wantSub: []string{`"defaultMode": "bypassPermissions"`, strconvQuote(testAutoAllowRule)},
		},
		{
			name:    "existing top-level defaultMode stays intact",
			initial: "{\n  \"defaultMode\": \"default\",\n  \"autoMode\": {\n    \"allow\": [\"$defaults\"]\n  }\n}",
			wantSub: []string{`"defaultMode": "default"`, strconvQuote(testAutoAllowRule)},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "settings.json")
			writeAutoAllowFixture(t, path, tc.initial)
			if _, err := ensureAutoAllowForTest(t, path, testAutoAllowRule, nil); err != nil {
				t.Fatalf("ensureAutoAllowForTest() error = %v", err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			text := string(got)
			for _, sub := range tc.wantSub {
				if !strings.Contains(text, sub) {
					t.Fatalf("settings missing %q:\n%s", sub, text)
				}
			}
			for _, sub := range tc.forbidSub {
				if strings.Contains(text, sub) {
					t.Fatalf("settings unexpectedly contains %q:\n%s", sub, text)
				}
			}
		})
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
	if _, err := ensureAutoAllowForTest(t, path, testAutoAllowRule, nil); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("settings link was replaced: %v %v", info, err)
	}
	status, err := verifyAutoAllowForTest(t, path, testAutoAllowRule)
	if err != nil || !status.Present {
		t.Fatalf("target rule = %+v, %v", status, err)
	}
}

func TestConsentedSettingsTargetMustRemainFixed(t *testing.T) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first.json"), filepath.Join(dir, "second.json")
	link := filepath.Join(dir, "settings.json")
	writeAutoAllowFixture(t, first, `{}`)
	writeAutoAllowFixture(t, second, `{}`)
	if err := os.Symlink(first, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	final, via, err := autoModeSettingsLocation(link)
	if err != nil || final != first || via != link {
		t.Fatalf("settings identity = %q, %q, %v", final, via, err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(second, link); err != nil {
		t.Fatal(err)
	}
	called := false
	if _, err := EnsureAutoAllowAt(final, via, nil, testAutoAllowRule, func(bool) error { called = true; return nil }); err == nil || called {
		t.Fatalf("moved-link apply = %v, callback = %t", err, called)
	}
	if _, err := CommitAutoAllowForgetAt(final, via, nil, testAutoAllowRule, func() (bool, error) { called = true; return true, nil }, nil); err == nil || called {
		t.Fatalf("moved-link forget = %v, callback = %t", err, called)
	}
	for _, path := range []string{first, second} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != `{}` {
			t.Fatalf("target %s changed: %q, %v", path, data, err)
		}
	}
}

func TestConsentedSettingsDirectoryLinkMustRemainFixed(t *testing.T) {
	for _, operation := range []string{"apply", "forget"} {
		t.Run(operation, func(t *testing.T) {
			home := t.TempDir()
			first, second := filepath.Join(home, "first"), filepath.Join(home, "second")
			for _, dir := range []string{first, second} {
				writeAutoAllowFixture(t, filepath.Join(dir, "settings.json"), `{}`)
			}
			config := filepath.Join(home, ".claude")
			if err := os.Symlink(first, config); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			final, via, err := AutoModeSettingsLocation(home)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(config); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(second, config); err != nil {
				t.Fatal(err)
			}
			called := false
			if operation == "apply" {
				_, err = EnsureAutoAllowAt(final, via, nil, testAutoAllowRule, func(bool) error { called = true; return nil })
			} else {
				_, err = CommitAutoAllowForgetAt(final, via, nil, testAutoAllowRule, func() (bool, error) { called = true; return true, nil }, nil)
			}
			if err == nil || called {
				t.Fatalf("moved directory link %s = %v, callback = %t, via = %q", operation, err, called, via)
			}
			for _, path := range []string{filepath.Join(first, "settings.json"), filepath.Join(second, "settings.json")} {
				data, readErr := os.ReadFile(path)
				if readErr != nil || string(data) != `{}` {
					t.Fatalf("target %s changed: %q, %v", path, data, readErr)
				}
			}
		})
	}
}

func TestConsentedFileIdentityMustRemainFixed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	identity, err := permlearn.AutoAllowSettingsIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(dir, "replacement.json")
	if err := os.WriteFile(replacement, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureAutoAllowAt(path, "", &identity, "Bash(make test)", nil); err == nil {
		t.Fatal("a replacement settings file inherited the original consent")
	}

	owned := filepath.Join(dir, "owned", "settings.json")
	if err := os.MkdirAll(filepath.Dir(owned), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(owned, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	ownedIdentity, err := permlearn.AutoAllowSettingsIdentity(owned)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureAutoAllowAt(owned, "", &ownedIdentity, "Bash(make test)", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyAutoAllowAt(owned, "", &ownedIdentity, "Bash(make test)"); err != nil {
		t.Fatalf("AMQ's atomic replacement did not refresh the identity: %v", err)
	}
}

func TestAutoAllowTransitionFailureLeavesSettingsUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	original := []byte("{}\n")
	writeAutoAllowFixture(t, path, string(original))
	identity, err := permlearn.AutoAllowSettingsIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := permlearn.OpenSettingsRuleRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = registry.Close() }()
	var held *os.File
	_, err = EnsureAutoAllowAt(path, "", &identity, testAutoAllowRule, func(added bool) error {
		if err := registry.BeginSettingsRuleWrite(path, testAutoAllowRule, "reference", added); err != nil {
			return err
		}
		held, err = os.OpenFile(strings.TrimSuffix(permlearn.SettingsRuleRegistryPath(path), ".json")+".lock", os.O_RDWR, 0o600)
		if err != nil {
			return err
		}
		locked, err := amqlock.TryLock(held)
		if err != nil || !locked {
			t.Fatalf("registry lock = %t, %v", locked, err)
		}
		return nil
	})
	if !errors.Is(err, permlearn.ErrRecordLockBusy) {
		t.Fatalf("locked transition = %v", err)
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil || !bytes.Equal(data, original) {
		t.Fatalf("failed transition changed settings: %q, %v", data, readErr)
	}
	if err := amqlock.Unlock(held); err != nil {
		t.Fatal(err)
	}
	_ = held.Close()
	added, err := EnsureAutoAllowAt(path, "", &identity, testAutoAllowRule, func(added bool) error {
		return registry.BeginSettingsRuleWrite(path, testAutoAllowRule, "reference", added)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.FinishSettingsRuleWrite(path, testAutoAllowRule, "reference", added); err != nil {
		t.Fatal(err)
	}
	remove, _, err := registry.SettingsRuleForgetAction(path, testAutoAllowRule, "reference")
	if err != nil || !remove {
		t.Fatalf("replayed add intent was lost: %t, %v", remove, err)
	}
}

func TestEnsureAutoAllowRetriesExternalWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	writeAutoAllowFixture(t, path, `{"model":"before","autoMode":{"allow":[]}}`)
	snapshot, err := readAutoModeSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	edited, _, err := editAutoAllow(snapshot.data, testAutoAllowRule, false)
	if err != nil {
		t.Fatal(err)
	}
	writeAutoAllowFixture(t, path, `{"model":"external","autoMode":{"allow":[]}}`)
	if _, err := writeAutoModeSnapshot(snapshot, edited); !errors.Is(err, errAutoModeSettingsChanged) {
		t.Fatalf("stale snapshot write = %v", err)
	}
	if _, err := ensureAutoAllowForTest(t, path, testAutoAllowRule, nil); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `"model":"external"`) || !strings.Contains(string(data), testAutoAllowRule) {
		t.Fatalf("external update was lost: %s", data)
	}
}

func TestAutoAllowInvalidSettingsRefusesWithoutWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	original := []byte(`{"model":"keep","autoMode":{"allow":[]},}`)
	writeAutoAllowFixture(t, path, string(original))
	if _, err := ensureAutoAllowForTest(t, path, testAutoAllowRule, nil); err == nil {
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
	removed, err := removeAutoAllowForTest(t, path, testAutoAllowRule)
	if err != nil || !removed {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), lookalike) || strings.Contains(string(data), strconvQuote(testAutoAllowRule)+`]`) {
		t.Fatalf("wrong rule removed: %s", data)
	}
	status, err := verifyAutoAllowForTest(t, path, testAutoAllowRule)
	if err != nil || status.Present {
		t.Fatalf("removed rule still present: %+v, %v", status, err)
	}
}

func TestVerifyAutoAllowWithClassifyAllShell(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	writeAutoAllowFixture(t, path, `{"autoMode":{"classifyAllShell":true,"allow":[`+strconvQuote(testAutoAllowRule)+`]}}`)
	status, err := verifyAutoAllowForTest(t, path, testAutoAllowRule)
	if err != nil || !status.Present {
		t.Fatalf("status = %+v, %v", status, err)
	}
}

func TestEnsureAutoAllowRefusesWrongClassifyTypeBeforeWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	original := []byte(`{"autoMode":{"classifyAllShell":"yes","allow":[]}}`)
	writeAutoAllowFixture(t, path, string(original))
	if _, err := ensureAutoAllowForTest(t, path, testAutoAllowRule, nil); err == nil {
		t.Fatal("string classifyAllShell was accepted")
	}
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, original) {
		t.Fatal("wrong-type settings changed")
	}
}

func TestEnsureAutoAllowEnforcesSizeBeforeRename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	original := `{"autoMode":{"allow":[]},"padding":"` + strings.Repeat("x", maxAutoModeSettingsBytes-100) + `"}`
	writeAutoAllowFixture(t, path, original)
	if _, err := ensureAutoAllowForTest(t, path, testAutoAllowRule, nil); err == nil {
		t.Fatal("oversized edit was accepted")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != original {
		t.Fatalf("oversized edit changed settings: %v", err)
	}
}

func TestAutoAllowJSONEscapesAndCRLF(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	original := "{\r\n  \"autoMode\": {\r\n    \"allow\": [\r\n      \"$defaults\",\r\n      \"https:\\/\\/example.com\\/\\uD83D\\uDE00\"\r\n    ]\r\n  }\r\n}"
	writeAutoAllowFixture(t, path, original)
	if _, err := ensureAutoAllowForTest(t, path, testAutoAllowRule, nil); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !bytes.Contains(data, []byte(",\r\n    ")) || bytes.Contains(bytes.ReplaceAll(data, []byte("\r\n"), nil), []byte("\n")) {
		t.Fatalf("line endings changed: %q", data)
	}
}

func TestRemoveAutoAllowMissingParentFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "settings.json")
	removed, err := removeAutoAllowForTest(t, path, testAutoAllowRule)
	if err == nil || removed {
		t.Fatalf("missing parent removal = %v, %v", removed, err)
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
