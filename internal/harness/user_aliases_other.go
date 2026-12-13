//go:build !darwin && !linux

package harness

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// readHarnessesSetting reads and parses the file on every platform, but this
// platform has no ownedfile owner/mode/no-follow validation: the file is read
// plainly, so the ownership guarantee is weaker than on darwin and linux. A
// configured alias still resolves, which is the point of the cross-platform read.
func readHarnessesSetting(dir string) ([]byte, bool, error) {
	path := filepath.Join(dir, "harnesses.json")
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, true, err
	}
	if !info.Mode().IsRegular() {
		return nil, true, &os.PathError{Op: "open", Path: path, Err: errors.New("harness aliases must be a regular file")}
	}
	const maxBytes = 64 << 10
	data, err := io.ReadAll(io.LimitReader(file, int64(maxBytes)+1))
	if err != nil {
		return nil, true, err
	}
	if len(data) > maxBytes {
		return nil, true, errors.New("harness aliases is too large")
	}
	return data, true, nil
}
