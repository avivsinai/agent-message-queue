//go:build !darwin && !linux

package cli

func claudeSeatStatusHostAllowed(root, me string, hostPID int) bool {
	return false
}
