//go:build darwin

package launch

// Numeric rows avoid ambiguous BSD -g session selection. No command text or
// credentials from unrelated processes enters the probe output.
func agyAcquireGroupListArgs() []string {
	return []string{"-A", "-x", "-o", "pid=,uid=,pgid=,state="}
}
