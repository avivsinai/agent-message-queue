package fsq

// BaseOwnsDirName reports whether a base queue reserves name for its own state.
func BaseOwnsDirName(name string) bool {
	switch name {
	case "agents", "meta", "bridge", "extensions":
		return true
	}
	return false
}
