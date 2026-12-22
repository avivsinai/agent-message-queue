//go:build !unix

package procgroup

import "context"

// CleanupAfterWait has no process group to clean on this platform.
func CleanupAfterWait(context.Context, int) error { return nil }
