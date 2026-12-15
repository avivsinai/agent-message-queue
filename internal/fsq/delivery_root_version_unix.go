//go:build darwin || linux

package fsq

import (
	"io/fs"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// VersionDir stats entries relative to one authorized open directory.
type VersionDir struct {
	file *os.File
}

// OpenVersionDir opens a directory below the queue root without following
// symlink escapes. One directory handle serves every entry in a scan.
func (r *DeliveryRoot) OpenVersionDir(name string) (*VersionDir, error) {
	file, err := r.root.Open(name)
	if err != nil {
		return nil, err
	}
	return &VersionDir{file: file}, nil
}

// Version returns one entry's change identity relative to the open directory.
func (d *VersionDir) Version(name string) (FileVersion, bool, error) {
	return VersionAt(int(d.file.Fd()), name, time.Now())
}

// Open opens one regular file relative to the held directory and detects a
// replacement between its lstat and open. The returned descriptor is the
// authority for both the header bytes and OpenVersion.
func (d *VersionDir) Open(name string) (*os.File, os.FileInfo, error) {
	parent := &layoutDirCapability{file: d.file}
	before, err := lstatLayoutNode(parent, name)
	if err != nil {
		return nil, nil, err
	}
	if before.kind != layoutNodeRegular {
		return nil, nil, fs.ErrInvalid
	}
	fd, err := unix.Openat(int(d.file.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	file := os.NewFile(uintptr(fd), name)
	if file == nil {
		_ = unix.Close(fd)
		return nil, nil, fs.ErrInvalid
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	after := unixLayoutInfo(stat)
	if after.kind != layoutNodeRegular || !sameLayoutNode(before, after) {
		_ = file.Close()
		return nil, nil, errLayoutIdentityChanged
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	if err := validateRegularNoFollowFile(name, info); err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	return file, info, nil
}

// Close releases the directory handle.
func (d *VersionDir) Close() error {
	return d.file.Close()
}
