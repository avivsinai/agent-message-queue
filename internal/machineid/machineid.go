// Package machineid reports a stable identity for this machine, independent
// of its network-derived host name. The identity is best-effort evidence: an
// empty string means no stable identity is available and callers must fall
// back to weaker same-machine signals such as the host name.
package machineid

import "sync"

// ID returns a stable identity for this machine, cached for the life of the
// process. On macOS it is the hardware platform UUID (IOPlatformUUID); on
// Linux it is the machine id. It returns "" when no stable identity is
// readable. Overridable for tests.
var ID = sync.OnceValue(func() string {
	return readPlatform()
})
