//go:build darwin

package launch

// Layout main uses Ghostty's own perform action equalize_splits; no PTY
// ioctl is needed because the lead's pane height comes from equalize.
