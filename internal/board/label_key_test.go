package board

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

var testLabelKey = bytes.Repeat([]byte{0x5a}, boardLabelKeySize)

func withTestLabelKeyModel(m Model) Model {
	m.labelKey = testLabelKey
	return m
}

func withTestLabelKeySnapshot(s Snapshot) Snapshot {
	s.labelKey = testLabelKey
	return s
}

func TestMain(m *testing.M) {
	key, err := loadBoardLabelKey()
	if err != nil {
		panic(err)
	}
	testLabelKey = key
	os.Exit(m.Run())
}

func TestKeyedLabelVectorAndDomainSeparation(t *testing.T) {
	key := bytes.Repeat([]byte{0x5a}, boardLabelKeySize)
	h := hmac.New(sha256.New, key)
	for _, part := range []string{"amq-board-public-v1", "amq", "amq", "/Users/alice/.amq"} {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(part)))
		_, _ = h.Write(size[:])
		_, _ = h.Write([]byte(part))
	}
	want := h.Sum(nil)
	if got := keyedLabel(key, "amq", "amq", "/Users/alice/.amq"); got != hex.EncodeToString(want) {
		t.Fatalf("keyed label = %q, want %x", got, want)
	}
	if keyedLabel(key, "amq", "amq", "/Users/alice/.amq") == keyedLabel(key, "codex-goals", "codex-goals", "/Users/alice/.amq") {
		t.Fatal("domain separation failed")
	}
	other := bytes.Repeat([]byte{0xa5}, boardLabelKeySize)
	if publicContainerRef(key, "amq", "/Users/alice/.amq").ID == publicContainerRef(other, "amq", "/Users/alice/.amq").ID {
		t.Fatal("different installs produced the same test label")
	}
	random := "4E4C7A4D-0000-4000-8000-000000000000"
	got := publicContainerRef(key, "cwd", random)
	if got.ID != opaqueContainerRef("cwd", random).ID || got.Kind != "container" {
		t.Fatalf("random native ref changed: %+v", got)
	}
}

func TestBoardLabelKeyCreatedOnceConcurrently(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board-label-key")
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

func TestBoardLabelKeyFaultsFailClosed(t *testing.T) {
	dir := t.TempDir()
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
