// Package procgroup owns process-group cleanup after a reaped probe.
// Unix implementations live here; unsupported platforms have no no-op
// cleanup that could pretend descendants were reaped.
package procgroup
