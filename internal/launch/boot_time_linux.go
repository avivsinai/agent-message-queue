//go:build linux

package launch

import (
	"os"
	"strconv"
	"strings"
	"time"
)

func currentBootTime() (time.Time, error) {
	stat, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}, err
	}
	for _, line := range strings.Split(string(stat), "\n") {
		if value, ok := strings.CutPrefix(line, "btime "); ok {
			boot, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err == nil && boot > 0 {
				return time.Unix(boot, 0), nil
			}
		}
	}
	return time.Time{}, errBootTimeUnavailable
}
