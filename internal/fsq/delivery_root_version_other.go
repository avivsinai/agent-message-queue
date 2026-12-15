//go:build !darwin && !linux

package fsq

// VersionDir reports no reusable identity without a kernel change time.
type VersionDir struct{}

// OpenVersionDir returns a directory whose entries always require content reads.
func (r *DeliveryRoot) OpenVersionDir(string) (*VersionDir, error) {
	return &VersionDir{}, nil
}

// Version marks the entry as unsettled on this platform.
func (d *VersionDir) Version(string) (FileVersion, bool, error) {
	return FileVersion{}, false, nil
}

// Close is a no-op on this platform.
func (d *VersionDir) Close() error { return nil }
