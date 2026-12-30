package board

import (
	"os"
	"time"
)

// ReadMachineLoad reads the whole computer. A file that cannot be read leaves
// its values unknown.
func ReadMachineLoad(at time.Time) MachineLoad {
	read := func(path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			return ""
		}
		return string(data)
	}
	return parseProcMachineLoad(at, read("/proc/loadavg"), read("/proc/stat"), read("/proc/meminfo"))
}
