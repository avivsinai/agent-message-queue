package workspace

import (
	"os"
	"strings"
)

// StableGitEnvironment removes every inherited Git override. Each command
// selects its repository explicitly, and local Git configuration cannot turn
// repository selection, transport, or a helper into an execution channel.
// Ordinary process settings and fixture home overrides remain available.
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
