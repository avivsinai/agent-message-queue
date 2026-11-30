//go:build darwin

package terminalrelay

import "golang.org/x/sys/unix"

// CI run 46250825651 observed saved terminal modes plus PENDIN after
// Restore. The modes are installed; input handling can clear this transient
// input-replay marker before a later read. Compare every mode, speed and
// control byte, excluding only PENDIN (XNU TIOCSETA, Codex review).
func terminalState(fd int) (any, error) {
	state, err := unix.IoctlGetTermios(fd, unix.TIOCGETA)
	if state != nil {
		state.Lflag &^= unix.PENDIN
	}
	return state, err
}
