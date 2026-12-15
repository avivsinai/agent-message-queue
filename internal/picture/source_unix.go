//go:build unix

package picture

import (
	"bytes"
	"encoding/binary"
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

func sourceSize(sourceRoot, source string) (int, error) {
	name, err := sourceName(sourceRoot, source)
	if err != nil {
		return 0, err
	}
	root, err := os.OpenRoot(sourceRoot)
	if err != nil {
		return 0, refuse("source_root", 1)
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return 0, refuse("source_type", 1)
	}
	if info.Size() > MaxFileBytes {
		return 0, refuse("file_size", 1)
	}
	return int(info.Size()), nil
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
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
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

func dimensions(mime string, data []byte) (int, int, error) {
	if mime != "image/webp" {
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		return cfg.Width, cfg.Height, err
	}
	return webPDimensions(data)
}

// webPDimensions reads only the VP8, VP8L, or VP8X header. PR 1 does not
// decode pixels; LP8 owns the bounded rendering decode.
func webPDimensions(data []byte) (int, int, error) {
	if len(data) < 30 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return 0, 0, errInvalidWebP
	}
	switch string(data[12:16]) {
	case "VP8 ":
		if !bytes.Equal(data[23:26], []byte{0x9d, 0x01, 0x2a}) {
			return 0, 0, errInvalidWebP
		}
		width := int(binary.LittleEndian.Uint16(data[26:28]) & 0x3fff)
		height := int(binary.LittleEndian.Uint16(data[28:30]) & 0x3fff)
		return width, height, nil
	case "VP8L":
		if data[20] != 0x2f {
			return 0, 0, errInvalidWebP
		}
		bits := binary.LittleEndian.Uint32(data[21:25])
		return int(bits&0x3fff) + 1, int((bits>>14)&0x3fff) + 1, nil
	case "VP8X":
		width := int(data[24]) | int(data[25])<<8 | int(data[26])<<16
		height := int(data[27]) | int(data[28])<<8 | int(data[29])<<16
		return width + 1, height + 1, nil
	default:
		return 0, 0, errInvalidWebP
	}
}

var errInvalidWebP = &Refusal{Code: "dimensions", Count: 1}
