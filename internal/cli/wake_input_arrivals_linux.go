//go:build linux

package cli

// Linux has no terminal input guard or arrival sensor.
func (g *wakeInputGuard) startDraftSensor(string) {}
