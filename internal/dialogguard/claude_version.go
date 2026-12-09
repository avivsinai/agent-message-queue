package dialogguard

// ClaudeVersion is a Claude Code major.minor.patch.
type ClaudeVersion [3]int

// AtLeast reports whether v is at or past floor.
func (v ClaudeVersion) AtLeast(floor ClaudeVersion) bool {
	for i := range v {
		if v[i] != floor[i] {
			return v[i] > floor[i]
		}
	}
	return true
}
