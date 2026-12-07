package selfupgrade

import "strings"

// WithInstalledImage returns env with the installed locator used by the next
// generation. All other entries retain their order and values.
func WithInstalledImage(env []string, path string) []string {
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, EnvInstalledImage+"=") {
			out = append(out, entry)
		}
	}
	return append(out, EnvInstalledImage+"="+path)
}
