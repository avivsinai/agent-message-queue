package fsq

import "slices"

var baseOwnsDirNames = []string{"agents", "bridge", "extensions", "meta", "threads"}

// BaseOwnsDirNames returns a copy of the directory names reserved for base
// queue state.
func BaseOwnsDirNames() []string {
	return slices.Clone(baseOwnsDirNames)
}

// BaseOwnsDirName reports whether a base queue reserves name for its own state.
func BaseOwnsDirName(name string) bool {
	return slices.Contains(baseOwnsDirNames, name)
}
