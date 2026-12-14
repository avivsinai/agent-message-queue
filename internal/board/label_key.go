package board

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const boardLabelKeySize = 32

// boardLabelKeyCrashPoint is a named test crash seam. Production leaves it nil.
var boardLabelKeyCrashPoint func() error

// loadBoardLabelKey returns the install-scoped public-label identity. There
// is deliberately no flag or environment override for its path or value.
func loadBoardLabelKey() ([]byte, error) {
	key, _, _, err := loadBoardLabelKeyIdentity()
	return key, err
}

func loadBoardLabelKeyIdentity() ([]byte, string, os.FileInfo, error) {
	dir, err := amqhome.EnsureDir()
	if err != nil {
		return nil, "", nil, fmt.Errorf("board label key home: %w", err)
	}
	path := filepath.Join(dir, "board-label-key")
	key, info, err := loadBoardLabelKeyAtIdentity(path)
	return key, path, info, err
}

func boardLabelKeyError(path string, err error, home bool) error {
	if home || errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("board label key %s: %w; restore a private readable and writable AMQ home and restart amq-board", path, err)
	}
	return fmt.Errorf("board label key %s: %w; remove only that file and restart amq-board to create a new key (public labels will change)", path, err)
}

func loadBoardLabelKeyAt(path string) ([]byte, error) {
	key, _, err := loadBoardLabelKeyAtIdentity(path)
	return key, err
}

func loadBoardLabelKeyAtIdentity(path string) ([]byte, os.FileInfo, error) {
	parent, err := os.Lstat(filepath.Dir(path))
	if err != nil {
		return nil, nil, boardLabelKeyError(path, err, true)
	}
	if !parent.IsDir() || parent.Mode()&os.ModeSymlink != 0 || !validBoardLabelKeyParentMode(parent.Mode()) {
		return nil, nil, boardLabelKeyError(path, fmt.Errorf("parent directory is not a private 0700 directory"), true)
	}
	var key []byte
	var info os.FileInfo
	err = lock.WithExclusiveFileLock(path+".lock", func() error {
		info, err = os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			key = make([]byte, boardLabelKeySize)
			if _, err := rand.Read(key); err != nil {
				return fmt.Errorf("create board label key: %w", err)
			}
			file, createErr := os.CreateTemp(filepath.Dir(path), ".board-label-key.tmp-*")
			if createErr != nil {
				return fmt.Errorf("create board label key: %w", createErr)
			}
			tempPath := file.Name()
			defer func() {
				if tempPath != "" {
					_ = os.Remove(tempPath)
				}
			}()
			_, writeErr := file.Write(key)
			if writeErr == nil && boardLabelKeyCrashPoint != nil {
				writeErr = boardLabelKeyCrashPoint()
			}
			syncErr := file.Sync()
			closeErr := file.Close()
			if writeErr != nil {
				return fmt.Errorf("write board label key: %w", writeErr)
			}
			if syncErr != nil {
				return fmt.Errorf("sync board label key: %w", syncErr)
			}
			if closeErr != nil {
				return fmt.Errorf("close board label key: %w", closeErr)
			}
			if err := os.Rename(tempPath, path); err != nil {
				return fmt.Errorf("publish board label key: %w", err)
			}
			tempPath = ""
			if err := fsq.SyncDir(filepath.Dir(path)); err != nil {
				return fmt.Errorf("sync board label key directory: %w", err)
			}
			info, err = os.Lstat(path)
		}
		if err != nil {
			return fmt.Errorf("read board label key metadata: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return errors.New("not a regular non-symlink file")
		}
		if !validBoardLabelKeyMode(info.Mode()) {
			return fmt.Errorf("mode is %04o, want 0600", info.Mode().Perm())
		}
		if key == nil {
			key, err = os.ReadFile(path)
			if err != nil {
				return fmt.Errorf("read board label key: %w", err)
			}
		}
		if len(key) != boardLabelKeySize {
			return fmt.Errorf("length is %d bytes, want %d", len(key), boardLabelKeySize)
		}
		current, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("read board label key metadata after reading: %w", err)
		}
		if !os.SameFile(info, current) || current.Size() != int64(boardLabelKeySize) {
			return errors.New("key changed while it was being read")
		}
		info = current
		return nil
	})
	if err != nil {
		return nil, nil, boardLabelKeyError(path, err, false)
	}
	return key, info, nil
}

func keyedLabel(key []byte, parts ...string) string {
	if len(key) != boardLabelKeySize {
		panic("board public label key is not initialized")
	}
	h := hmac.New(sha256.New, key)
	for _, part := range append([]string{"amq-board-public-v1"}, parts...) {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(part)))
		_, _ = h.Write(size[:])
		_, _ = io.WriteString(h, part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func publicContainerRef(key []byte, source, raw string) Ref {
	pathDerived := source == "amq" || (source == "codex-goals" || source == claudeTasksSource) && !ValidHarnessID(raw)
	if !pathDerived {
		ref := opaqueContainerRef(source, raw)
		ref.Kind = "container"
		return ref
	}
	return Ref{Kind: "container", ID: keyedLabel(key, source, source, raw)[:12]}
}

func publicClaudeBindingRef(key []byte, source, raw string) string {
	if claudeContainerRef.MatchString(raw) {
		return raw
	}
	if source == claudeHomeRefSource {
		return "container:" + keyedLabel(key, source, source, raw)[:12]
	}
	return claudeBindingRef(source, raw)
}

func publicEvidenceUnitID(key []byte, id string) string {
	if !strings.HasPrefix(id, "unit-") || strings.HasPrefix(id, "unit-v1-") {
		return id
	}
	return "unit-v1-" + keyedLabel(key, "evidence-unit", "unit", id)[:32]
}

func publicRequestEvidenceDigest(key []byte, rawDigest string) string {
	return keyedLabel(key, "request-evidence", "request", rawDigest)
}

func publicWorktreeSuffix(key []byte, path string) string {
	return keyedLabel(key, "worktree", "", filepath.Clean(path))[:8]
}
