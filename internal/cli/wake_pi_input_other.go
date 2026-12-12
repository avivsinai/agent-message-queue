//go:build !darwin && !linux

package cli

// Pi startup screen probing is available only on the supported Unix terminal
// backends. Other platforms keep the existing injection behavior.
func (*wakeConfig) waitForPiFirstInput() bool { return true }
