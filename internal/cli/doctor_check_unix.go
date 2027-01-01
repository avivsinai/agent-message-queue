//go:build darwin || linux

package cli

type doctorCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // ok, warn, error
	Message string `json:"message,omitempty"`
	// dialogHookNeedsInstall distinguishes missing or stale hooks from
	// installed hooks that need trust, enablement, or another repair.
	dialogHookNeedsInstall bool
}
