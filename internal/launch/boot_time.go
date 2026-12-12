package launch

import (
	"errors"
	"time"
)

var errBootTimeUnavailable = errors.New("boot time unavailable")

// CurrentBootTime returns the OS wall-clock boot time. Adoption uses it to
// distinguish files no process from an earlier boot can still modify.
func CurrentBootTime() (time.Time, error) { return currentBootTime() }
