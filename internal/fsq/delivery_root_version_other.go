//go:build !darwin && !linux

package fsq

// FileVersion is unavailable without a kernel change time. Callers must read
// the content instead of reusing derived data.
func (r *DeliveryRoot) FileVersion(string) (FileVersion, bool, error) {
	return FileVersion{}, false, nil
}
