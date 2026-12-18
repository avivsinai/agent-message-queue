package launch

// AgyAdoptionVerifiedVersion is the release whose real per-conversation DB,
// workspace metadata, parent/root links, and completed transcript were captured.
const AgyAdoptionVerifiedVersion = "1.5.32"

// AgyAdoptionVersionSupported reports whether the installed agy is at least
// the verified release. It reads the installed version, not the version that
// wrote a conversation. Capture and resume have their own lower floor.
func AgyAdoptionVersionSupported(version string) bool {
	return releaseAtLeast(version, AgyAdoptionVerifiedVersion)
}
