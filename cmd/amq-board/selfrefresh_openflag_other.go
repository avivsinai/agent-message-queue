//go:build !darwin && !linux

package main

import "os"

// openRecordFlags fall back to plain read-only on non-Unix platforms;
// the capability check in ownedUID fails closed there.
const openRecordFlags = os.O_RDONLY
