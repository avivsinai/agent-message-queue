//go:build darwin || linux

package ownedfile

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// ReadSetting pins the user directory before opening its child.
func ReadSetting(dir, name, label string, maxBytes int, requiredMode os.FileMode) ([]byte, bool, error) {
	// An absent setting contributes no configuration, even when its directory
	// would be refused for a file that exists.
	if _, err := os.Lstat(filepath.Join(dir, name)); errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, false, nil
	}
	home, err := OpenDirectory(dir, "AMQ home directory")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		if info, statErr := os.Lstat(dir); statErr == nil && info.IsDir() && info.Mode().Perm()&0o022 != 0 {
			err = fmt.Errorf("%w; run chmod 700 %s", err, dir)
		}
		return nil, true, err
	}
	defer func() { _ = home.Close() }()
	raw, _, exists, err := ReadAt(int(home.Fd()), name, label, filepath.Join(dir, name), maxBytes, requiredMode)
	return raw, exists, err
}

func OpenDirectory(path, label string) (*os.File, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("stat %s %s: %w", label, path, err)
	}
	if err := ValidateDirectory(label, path, before); err != nil {
		return nil, err
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s %s: %w", label, path, err)
	}
	file := os.NewFile(uintptr(fd), path)
	opened, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("stat opened %s %s: %w", label, path, err)
	}
	if err := ValidateDirectory(label, path, opened); err != nil {
		_ = file.Close()
		return nil, err
	}
	after, err := os.Lstat(path)
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("re-stat %s %s: %w", label, path, err)
	}
	if err := ValidateDirectory(label, path, after); err != nil {
		_ = file.Close()
		return nil, err
	}
	// Directory ctime changes for ordinary child creates/removes. Device+inode
	// identity is the stable capability boundary here; the metadata files inside
	// it retain the stricter ctime-aware generation checks.
	if !os.SameFile(before, opened) || !os.SameFile(opened, after) {
		_ = file.Close()
		return nil, NewSnapshotReadChangedError(
			fmt.Errorf("%s %s changed while opening", label, path),
		)
	}
	return file, nil
}

func ValidateDirectory(label, path string, info os.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%s %s must be a directory, not a symlink", label, path)
	}
	return ValidatePathOwnership(label, path, info)
}

// ReadAt reads the same owned regular file throughout. A zero
// requiredMode allows any mode the ownership check accepts.
func ReadAt(dirfd int, name, label, path string, maxBytes int, requiredMode os.FileMode) ([]byte, os.FileInfo, bool, error) {
	open := func() (*os.File, error) {
		fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return nil, err
		}
		return os.NewFile(uintptr(fd), path), nil
	}
	file, err := open()
	if err != nil {
		if err == unix.ENOENT {
			return nil, nil, false, nil
		}
		if err == unix.ELOOP {
			return nil, nil, true, fmt.Errorf("%s %s must not be a symlink", label, path)
		}
		return nil, nil, true, fmt.Errorf("open %s: %w", label, err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, true, fmt.Errorf("stat %s: %w", label, err)
	}
	if !info.Mode().IsRegular() {
		return nil, nil, true, fmt.Errorf("%s %s must be a regular file", label, path)
	}
	if got := info.Mode().Perm(); requiredMode != 0 && got != requiredMode {
		return nil, nil, true, fmt.Errorf("%s %s mode is %o, want %04o", label, path, got, requiredMode)
	}
	if err := ValidatePathOwnership(label, path, info); err != nil {
		return nil, nil, true, err
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(maxBytes)+1))
	if err != nil {
		return nil, nil, true, fmt.Errorf("read %s: %w", label, err)
	}
	if len(data) > maxBytes {
		return nil, nil, true, fmt.Errorf("%s %s is too large", label, path)
	}
	pathFile, err := open()
	if err != nil {
		return nil, nil, true, fmt.Errorf("re-open %s: %w", label, err)
	}
	pathInfo, statErr := pathFile.Stat()
	_ = pathFile.Close()
	if statErr != nil {
		return nil, nil, true, fmt.Errorf("re-stat %s: %w", label, statErr)
	}
	if !SameIdentity(info, pathInfo) {
		return nil, nil, true, NewSnapshotReadChangedError(
			fmt.Errorf("%s changed while opening", label),
		)
	}
	return data, info, true, nil
}
