//go:build !darwin && !linux

package fsq

import (
	"os"
	"path/filepath"
)

// VersionDir reports no reusable identity without a kernel change time.
type VersionDir struct {
	root *DeliveryRoot
	dir  string
}

// OpenVersionDir returns a directory whose entries always require content reads.
func (r *DeliveryRoot) OpenVersionDir(name string) (*VersionDir, error) {
	return &VersionDir{root: r, dir: name}, nil
}

// Open reads through the queue root on platforms without directory versions.
func (d *VersionDir) Open(name string) (*os.File, os.FileInfo, error) {
	return d.root.OpenRegularNoFollow(filepath.Join(d.dir, name))
}

// Version marks the entry as unsettled on this platform.
func (d *VersionDir) Version(string) (FileVersion, bool, error) {
	return FileVersion{}, false, nil
}

// Close is a no-op on this platform.
func (d *VersionDir) Close() error { return nil }
