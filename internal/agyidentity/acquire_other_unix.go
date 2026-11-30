//go:build unix && !darwin

package agyidentity

// Linux procps -g selects a session, not a PGID. Enumerate numeric rows and
// filter the exact process group in inspectOwnedAcquireGroup instead.
func acquireGroupListArgs() []string {
	return []string{"-e", "-o", "pid=,uid=,pgid=,stat="}
}
