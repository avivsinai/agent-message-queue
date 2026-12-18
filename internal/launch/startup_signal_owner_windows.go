//go:build windows

package launch

import "os"

func startupSignalFileOwnedByCurrentUser(os.FileInfo) bool {
	// Portable FileInfo cannot prove the Windows owner SID. Fail closed.
	return false
}
