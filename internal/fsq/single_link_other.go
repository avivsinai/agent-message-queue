//go:build !unix

package fsq

import "os"

// SingleLink reports whether a regular file has exactly one directory entry.
func SingleLink(os.FileInfo) bool { return false }
