package launch

// AgyAdoptionVerifiedVersion is the release whose real per-conversation DB,
// workspace metadata, parent/root links, and completed transcript were captured.
const AgyAdoptionVerifiedVersion = "1.5.32"

// AgyAdoptionVersionSupported pins native adoption to the verified metadata
// layout. Capture and resume have their own lower compatibility floor.
func AgyAdoptionVersionSupported(version string) bool {
	return releaseAtLeast(version, AgyAdoptionVerifiedVersion)
}
