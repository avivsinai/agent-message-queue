//go:build darwin

package selfupgrade

func syncControllerDirectory(path string) error { return syncDir(path) }
