// Package sessionpin declares the environment variable names that carry an
// inherited AMQ session pin. It is the single declaration of the names: every
// reader and writer imports these constants, so a renamed variable can never
// leave one site reading an empty value (a fail-open pin).
//
// The package is a leaf with no dependencies so every layer, including the
// bus, may import it.
package sessionpin

const (
	// EnvRoot is the queue root directory of the pinned session.
	EnvRoot = "AM_ROOT"
	// EnvBaseRoot is the authorized parent root of the pinned session.
	EnvBaseRoot = "AM_BASE_ROOT"
	// EnvSession is the pinned session identity (empty means exact-root context).
	EnvSession = "AM_SESSION"
	// EnvRootID is the opaque physical identity token for AM_ROOT when available.
	EnvRootID = "AM_ROOT_ID"
	// EnvBaseRootID is the opaque physical identity token for AM_BASE_ROOT when available.
	EnvBaseRootID = "AM_BASE_ROOT_ID"
	// EnvMe is the default agent handle of the pinned session.
	EnvMe = "AM_ME"
)
