//go:build !darwin && !linux

package board

import "time"

// ReadMachineLoad has no supported reading on this platform: every value is
// unknown.
func ReadMachineLoad(at time.Time) MachineLoad {
	return MachineLoad{At: at.UTC()}
}
