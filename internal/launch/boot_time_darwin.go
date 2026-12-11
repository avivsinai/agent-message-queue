//go:build darwin

package launch

import "time"

func currentBootTime() (time.Time, error) {
	boot, err := readDarwinBootTime()
	if err != nil {
		return time.Time{}, err
	}
	if boot == nil {
		return time.Time{}, errBootTimeUnavailable
	}
	sec, nsec := boot.Unix()
	if sec <= 0 {
		return time.Time{}, errBootTimeUnavailable
	}
	return time.Unix(sec, nsec), nil
}
