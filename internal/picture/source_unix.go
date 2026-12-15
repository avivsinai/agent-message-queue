//go:build unix

package picture

import (
	"bytes"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func sourceName(sourceRoot, source string) (string, error) {
	if sourceRoot == "" || source == "" {
		return "", refuse("source_path", 1)
	}
	name := source
	if filepath.IsAbs(name) {
		var err error
		name, err = filepath.Rel(sourceRoot, name)
		if err != nil {
			return "", refuse("path_escape", 1)
		}
	}
	name = filepath.Clean(name)
	if name == "." || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) || filepath.IsAbs(name) {
		return "", refuse("path_escape", 1)
	}
	return name, nil
}

func readSource(sourceRoot, source string) ([]byte, error) {
	name, err := sourceName(sourceRoot, source)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(sourceRoot)
	if err != nil {
		return nil, refuse("source_root", 1)
	}
	defer func() { _ = root.Close() }()
	before, err := root.Lstat(name)
	if err != nil || !before.Mode().IsRegular() {
		return nil, refuse("source_type", 1)
	}
	if before.Size() > MaxFileBytes {
		return nil, refuse("file_size", 1)
	}
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, refuse("source_type", 1)
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		return nil, refuse("source_type", 1)
	}
	if !fsq.SingleLink(opened) {
		return nil, refuse("hard_link", 1)
	}
	if opened.Size() > MaxFileBytes {
		return nil, refuse("file_size", 1)
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxFileBytes+1))
	if err != nil {
		return nil, refuse("source_read", 1)
	}
	if len(data) > MaxFileBytes {
		return nil, refuse("file_size", 1)
	}
	return data, nil
}

func dimensions(_ string, data []byte) (int, int, int64, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0, 0, refuse("decode", 1)
	}
	return cfg.Width, cfg.Height, decodedPictureBytes(cfg), nil
}
