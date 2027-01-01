//go:build linux

package cli

import "errors"

func startWakeInputArrivals(*wakeInputGuard, string) error {
	return errors.New("wake input arrival sensor requires Darwin")
}
