package edge

import "path/filepath"

// ClaudeSubagentSession returns the owning session for a direct or workflow
// subagent transcript. Native session files return an empty string.
func ClaudeSubagentSession(path string) string {
	dir := filepath.Dir(path)
	if filepath.Base(dir) == "subagents" {
		return filepath.Base(filepath.Dir(dir))
	}
	if filepath.Base(filepath.Dir(filepath.Dir(dir))) == "subagents" && filepath.Base(filepath.Dir(dir)) == "workflows" {
		return filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(dir))))
	}
	return ""
}
