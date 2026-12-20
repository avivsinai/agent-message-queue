package fsq

import "slices"

var baseOwnsDirNames = []string{"agents", "bridge", "extensions", "meta", "threads"}

// BaseOwnsDirNames returns the directory names a base queue reserves for its
// own state. The sorted copy is safe for views to publish as their name rule.
func BaseOwnsDirNames() []string {
	return slices.Clone(baseOwnsDirNames)
}

// BaseOwnsDirName reports whether a base queue reserves name for its own state.
func BaseOwnsDirName(name string) bool {
	return slices.Contains(baseOwnsDirNames, name)
}
