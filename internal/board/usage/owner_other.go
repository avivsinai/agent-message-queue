//go:build !unix

package usage

import "os"

func ownedByCurrentUser(os.FileInfo) bool { return false }

// openRecordedNoFollow refuses on platforms without no-follow and non-blocking
// open flags; callers skip the recorded-file route instead of falling back.
func openRecordedNoFollow(string) (*os.File, string) {
	return nil, "no-follow open unsupported on this platform"
}
