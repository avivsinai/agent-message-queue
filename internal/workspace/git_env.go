package workspace

import (
	"os"
	"strings"
)

// pushRoutingGitEnvironment retains the configuration inputs that can select
// a real push destination. Repository aliases, executable overrides, and
// transport overrides stay excluded. The remaining keys are read only by the
// metadata commands in repository_facts.go, which disable hooks and filters.
func pushRoutingGitEnvironment(environ []string) []string {
	out := make([]string, 0, len(environ)+6)
	for _, entry := range environ {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(key)
		switch {
		case upper == "GIT_CONFIG_GLOBAL", upper == "GIT_CONFIG_SYSTEM", upper == "GIT_CONFIG_NOSYSTEM",
			upper == "GIT_CONFIG_COUNT", upper == "GIT_CONFIG_PARAMETERS",
			strings.HasPrefix(upper, "GIT_CONFIG_KEY_"), strings.HasPrefix(upper, "GIT_CONFIG_VALUE_"):
			out = append(out, entry)
		case strings.HasPrefix(upper, "GIT_"), strings.HasPrefix(upper, "SSH_ASKPASS"):
			continue
		default:
			out = append(out, entry)
		}
	}
	return append(out,
		"GIT_ATTR_NOSYSTEM=1",
		"GIT_NO_LAZY_FETCH=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
	)
}

// StableGitEnvironment removes inherited Git (`GIT_*`) overrides and
// SSH_ASKPASS* settings. It retains ordinary process environment entries,
// including HTTP_PROXY and HTTPS_PROXY. Selected repository configuration
// stays in scope. A configured SSH command, proxy, remote or credential helper
// remains trusted to execute when that transport needs it; this filters
// inherited executable overrides, not repository-owned transport code.
func StableGitEnvironment(environ []string) []string {
	out := make([]string, 0, len(environ)+6)
	for _, entry := range environ {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(key)
		if strings.HasPrefix(upper, "GIT_") || strings.HasPrefix(upper, "SSH_ASKPASS") {
			continue
		}
		out = append(out, entry)
	}
	return append(out,
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_ATTR_NOSYSTEM=1",
		"GIT_NO_LAZY_FETCH=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
	)
}
