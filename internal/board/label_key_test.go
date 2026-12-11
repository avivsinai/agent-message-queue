package board

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

var testLabelKey = bytes.Repeat([]byte{0x5a}, boardLabelKeySize)

func withLabelKeySnapshot(s Snapshot, labelKey []byte) Snapshot {
	s.labelKey = slices.Clone(labelKey)
	return s
}

func withTestLabelKeyModel(m Model) Model {
	m.labelKey = testLabelKey
	return m
}

func TestMain(m *testing.M) {
	realHome, err := os.UserHomeDir()
	if err != nil {
		panic(err)
	}
	realKey := filepath.Join(realHome, ".amq", "board-label-key")
	before, beforeErr := os.Stat(realKey)
	if beforeErr != nil && !os.IsNotExist(beforeErr) {
		panic(beforeErr)
	}
	home, err := os.MkdirTemp("", "amq-board-label-tests-")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("HOME", home); err != nil {
		panic(err)
	}
	if err := os.Mkdir(filepath.Join(home, ".amq"), 0o700); err != nil {
		panic(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "board-label-key"), testLabelKey, 0o600); err != nil {
		panic(err)
	}
	code := m.Run()
	after, afterErr := os.Stat(realKey)
	switch {
	case afterErr != nil && !os.IsNotExist(afterErr):
		panic(afterErr)
	case beforeErr == nil && afterErr != nil,
		beforeErr != nil && afterErr == nil,
		beforeErr == nil && afterErr == nil && (before.Size() != after.Size() || before.ModTime() != after.ModTime() || !os.SameFile(before, after)):
		panic("test touched the real board label key")
	}
	_ = os.RemoveAll(home)
	os.Exit(code)
}

func TestKeyedLabelVectorAndDomainSeparation(t *testing.T) {
	key := bytes.Repeat([]byte{0x5a}, boardLabelKeySize)
	h := hmac.New(sha256.New, key)
	for _, part := range []string{"amq-board-public-v1", "amq", "amq", "/home/alice/.amq"} {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(part)))
		_, _ = h.Write(size[:])
		_, _ = h.Write([]byte(part))
	}
	want := h.Sum(nil)
	if got := keyedLabel(key, "amq", "amq", "/home/alice/.amq"); got != hex.EncodeToString(want) {
		t.Fatalf("keyed label = %q, want %x", got, want)
	}
	if keyedLabel(key, "amq", "amq", "/home/alice/.amq") == keyedLabel(key, "codex-goals", "codex-goals", "/home/alice/.amq") {
		t.Fatal("domain separation failed")
	}
	if got, want := publicContainerRef(key, "amq", "/home/alice/.amq").ID, keyedLabel(key, "amq", "amq", "/home/alice/.amq")[:12]; got != want {
		t.Fatalf("AMQ call site lost its domain: got %q want %q", got, want)
	}
	if publicContainerRef(key, "amq", "/home/alice/.amq").ID == publicContainerRef(key, "codex-goals", "/home/alice/.amq").ID {
		t.Fatal("source kind was dropped from public container HMAC")
	}
	if publicContainerRef(key, "amq", "/home/alice/.amq").ID == opaqueContainerRef("amq", "/home/alice/.amq").ID {
		t.Fatal("a guessed AMQ path kept its unsalted reference")
	}
	if publicContainerRef(key, "codex-goals", "/home/alice/.codex").ID == opaqueContainerRef("codex-goals", "/home/alice/.codex").ID {
		t.Fatal("a guessed Codex path kept its unsalted reference")
	}
	claudeNamespace := ClaudeListKey("/home/alice/.claude", "custom-list")
	claudePublic, ok := publicNativeNamespace(key, claudeTasksSource, claudeNamespace)
	wantClaude := claudeTasksSource + ":" + keyedLabel(key, claudeTasksSource, claudeTasksSource, claudeNamespace)[:12]
	if !ok || claudePublic != wantClaude || claudePublic == claudeTasksSource+":"+opaqueContainerRef(claudeTasksSource, claudeNamespace).ID {
		t.Fatalf("Claude namespace lost its keyed domain: got %q want %q", claudePublic, wantClaude)
	}
	if got, want := publicRequestEvidenceDigest(key, "raw-digest"), keyedLabel(key, "request-evidence", "request", "raw-digest"); got != want {
		t.Fatalf("request evidence lost its domain: got %q want %q", got, want)
	}
	if got, want := publicWorktreeSuffix(key, "/home/alice/worktrees/demo"), keyedLabel(key, "worktree", "", "/home/alice/worktrees/demo")[:8]; got != want {
		t.Fatalf("worktree call site lost its domain: got %q want %q", got, want)
	}
	worktreeHash := sha256.Sum256([]byte("/home/alice/worktrees/demo"))
	if publicWorktreeSuffix(key, "/home/alice/worktrees/demo") == hex.EncodeToString(worktreeHash[:4]) {
		t.Fatal("a guessed worktree path kept its unsalted suffix")
	}
	other := bytes.Repeat([]byte{0xa5}, boardLabelKeySize)
	if publicContainerRef(key, "amq", "/home/alice/.amq").ID == publicContainerRef(other, "amq", "/home/alice/.amq").ID {
		t.Fatal("different installs produced the same test label")
	}
	random := "4e4c7a4d-0000-4000-8000-000000000000"
	got := publicContainerRef(key, "cwd", random)
	if got.ID != opaqueContainerRef("cwd", random).ID || got.Kind != "container" {
		t.Fatalf("random native ref changed: %+v", got)
	}
	if got := publicContainerRef(key, "codex-goals", random).ID; got != opaqueContainerRef("codex-goals", random).ID {
		t.Fatalf("random Codex container changed: %q", got)
	}
}

func TestPublicFacesContainNoLabelKeyOrLegacyAnchor(t *testing.T) {
	const rawKey = "/home/alice/.amq#message-1"
	message := requestMessage("message-1", "todo", "work", "lead", []string{"worker"}, "s1", requestNow)
	message.Namespace = "/home/alice/.amq"
	message.Root = "/home/alice/.amq/s1"
	message.Key = rawKey
	message.Copies = []MessageCopy{{Root: message.Root, Session: "s1", Agents: []string{"lead", "worker"}}}
	model := requestSnapshot(message).Project(DefaultConfig(), requestNow, "test")
	jsonBytes, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	var html, text bytes.Buffer
	if err := WriteHTML(&html, model, ""); err != nil {
		t.Fatal(err)
	}
	if err := WriteText(&text, model); err != nil {
		t.Fatal(err)
	}
	if len(model.Requests.Recent) != 1 {
		t.Fatalf("request anchor fixture = %+v", model.Requests)
	}
	currentAnchorHash := sha256.Sum256([]byte(model.Requests.Recent[0].Message.Key))
	currentAnchor := base64.RawURLEncoding.EncodeToString(currentAnchorHash[:12])
	if !bytes.Contains(html.Bytes(), []byte(currentAnchor)) {
		t.Fatal("real request did not render its current anchor")
	}
	legacyAnchorHash := sha256.Sum256([]byte(rawKey))
	legacyAnchor := base64.RawURLEncoding.EncodeToString(legacyAnchorHash[:12])
	for name, output := range map[string][]byte{"json": jsonBytes, "html": html.Bytes(), "text": text.Bytes()} {
		if bytes.Contains(output, testLabelKey) || bytes.Contains(output, []byte(hex.EncodeToString(testLabelKey))) {
			t.Fatalf("%s contains the label key", name)
		}
		if bytes.Contains(output, []byte(legacyAnchor)) {
			t.Fatalf("%s contains the legacy unsalted anchor", name)
		}
	}
}

func TestBoardLabelKeyCreatedOnceConcurrently(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "board-label-key")
	const readers = 16
	keys := make([][]byte, readers)
	errs := make([]error, readers)
	var wg sync.WaitGroup
	for i := range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			keys[i], errs[i] = loadBoardLabelKeyAt(path)
		}()
	}
	wg.Wait()
	for i := range readers {
		if errs[i] != nil {
			t.Fatalf("reader %d: %v", i, errs[i])
		}
		if !bytes.Equal(keys[i], keys[0]) || len(keys[i]) != boardLabelKeySize {
			t.Fatalf("reader %d got a different key", i)
		}
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("key mode = %v, want 0600", info.Mode())
		}
	}
}

func TestBoardLabelKeyIgnoresEnvironmentOverrides(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	override := filepath.Join(t.TempDir(), "forced-key")
	forced := bytes.Repeat([]byte{0x11}, boardLabelKeySize)
	if err := os.WriteFile(override, forced, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AMQ_BOARD_LABEL_KEY", hex.EncodeToString(forced))
	t.Setenv("AMQ_BOARD_LABEL_KEY_PATH", override)
	t.Setenv("AMQ_BOARD_LABEL_KEY_FILE", override)
	key, err := loadBoardLabelKey()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(key, forced) {
		t.Fatal("environment supplied the label key")
	}
	if _, err := os.Stat(filepath.Join(home, ".amq", "board-label-key")); err != nil {
		t.Fatalf("key was not created below HOME: %v", err)
	}
}

func TestBoardLabelKeyParentMustBePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix directory modes do not apply")
	}
	for _, mode := range []os.FileMode{0o777, 0o500} {
		dir := t.TempDir()
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		_, err := loadBoardLabelKeyAt(filepath.Join(dir, "board-label-key"))
		if err == nil || !strings.Contains(err.Error(), "restore a private readable and writable AMQ home") || strings.Contains(err.Error(), "remove only") {
			t.Fatalf("parent mode %v error = %v", mode, err)
		}
	}
}

func TestStoreRefusesLabelKeyReplacedWhileRunning(t *testing.T) {
	for _, test := range []struct {
		name    string
		replace func(replacement, path string) error
	}{
		{name: "rename", replace: os.Rename},
		{name: "same inode overwrite", replace: func(replacement, path string) error {
			data, err := os.ReadFile(replacement)
			if err != nil {
				return err
			}
			return os.WriteFile(path, data, 0o600)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			base := t.TempDir()
			identity, err := fsq.StableTreeIdentity(base)
			if err != nil {
				t.Fatal(err)
			}
			store, err := NewStore(base, identity, "host-test")
			if err != nil {
				t.Fatal(err)
			}
			keyPath := filepath.Join(home, ".amq", "board-label-key")
			replacement := filepath.Join(home, ".amq", "replacement")
			if err := os.WriteFile(replacement, bytes.Repeat([]byte{0x99}, boardLabelKeySize), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := test.replace(replacement, keyPath); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Read(); err == nil || !strings.Contains(err.Error(), "changed while the board was running") {
				t.Fatalf("replaced running key was accepted: %v", err)
			}
		})
	}
}

func TestBoardLabelKeyReplacementReadsNewIdentity(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "board-label-key")
	first, err := loadBoardLabelKeyAt(path)
	if err != nil {
		t.Fatal(err)
	}
	replacement := bytes.Repeat([]byte{0x33}, boardLabelKeySize)
	if err := os.WriteFile(path, replacement, 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := loadBoardLabelKeyAt(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, second) || !bytes.Equal(second, replacement) {
		t.Fatal("replacement did not produce the new identity")
	}
}

func TestBoardLabelKeyFaultsFailClosed(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	valid := bytes.Repeat([]byte{0x42}, boardLabelKeySize)
	t.Run("corrupt", func(t *testing.T) {
		path := filepath.Join(dir, "corrupt")
		if err := os.WriteFile(path, []byte("short"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadBoardLabelKeyAt(path); err == nil {
			t.Fatal("corrupt key was accepted")
		}
	})
	t.Run("symlink", func(t *testing.T) {
		target := filepath.Join(dir, "target")
		path := filepath.Join(dir, "link")
		if err := os.WriteFile(target, valid, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		if _, err := loadBoardLabelKeyAt(path); err == nil {
			t.Fatal("symlink key was accepted")
		}
	})
	t.Run("directory", func(t *testing.T) {
		path := filepath.Join(dir, "directory")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := loadBoardLabelKeyAt(path); err == nil {
			t.Fatal("directory key was accepted")
		}
	})
	if runtime.GOOS != "windows" {
		t.Run("permission denied", func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("root bypasses file permissions")
			}
			path := filepath.Join(dir, "permission")
			if err := os.WriteFile(path, valid, 0o000); err != nil {
				t.Fatal(err)
			}
			if _, err := loadBoardLabelKeyAt(path); err == nil {
				t.Fatal("unreadable key was accepted")
			}
		})
		t.Run("wrong mode", func(t *testing.T) {
			path := filepath.Join(dir, "mode")
			if err := os.WriteFile(path, valid, 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := loadBoardLabelKeyAt(path); err == nil {
				t.Fatal("wrong-mode key was accepted")
			}
		})
	}
}
