//go:build !darwin && !linux

package launch

import "time"

func currentBootTime() (time.Time, error) { return time.Time{}, errBootTimeUnavailable }
