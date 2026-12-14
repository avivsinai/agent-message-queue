//go:build !unix

package fsq

import "os"

// SingleLink reports whether a regular file has exactly one directory entry.
func SingleLink(os.FileInfo) bool { return false }

// LinkCount returns zero when the link count is unavailable.
func LinkCount(os.FileInfo) uint64 { return 0 }
