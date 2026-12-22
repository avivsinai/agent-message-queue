//go:build unix && !darwin

package launch

// Linux procps -g selects a session, not a PGID. Enumerate numeric rows and
// filter the exact process group in inspectOwnedAgyAcquireGroup instead.
func agyAcquireGroupListArgs() []string {
	return []string{"-e", "-o", "pid=,uid=,pgid=,stat="}
}
