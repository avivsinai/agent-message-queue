//go:build darwin || linux

package fsq

import (
	"os"
	"time"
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

// Close releases the directory handle.
func (d *VersionDir) Close() error {
	return d.file.Close()
}
