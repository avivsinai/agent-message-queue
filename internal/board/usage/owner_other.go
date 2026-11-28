//go:build !unix

package usage

import "os"

func ownedByCurrentUser(os.FileInfo) bool { return false }
