//go:build !darwin && !linux

package cli

func inspectWakeBinaryStalenessPlatform(
	wakeLockInspection,
	resolvedWakeBinary,
) (wakeBinaryStaleness, error) {
	// The comparison runs only on darwin and linux; say so instead of
	// reporting a bare not-stale the user cannot tell from a real check.
	return wakeBinaryStaleness{Reason: "wake binary staleness check is not available on this platform"}, nil
}
