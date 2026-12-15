//go:build darwin || linux

package fsq

import (
	"path/filepath"
	"time"
)

// FileVersion returns the change identity of one entry below the authorized
// queue root. The parent capability prevents symlink escapes.
func (r *DeliveryRoot) FileVersion(name string) (FileVersion, bool, error) {
	clean := filepath.Clean(name)
	parent, err := r.root.Open(filepath.Dir(clean))
	if err != nil {
		return FileVersion{}, false, err
	}
	defer func() { _ = parent.Close() }()
	return VersionAt(int(parent.Fd()), filepath.Base(clean), time.Now())
}
