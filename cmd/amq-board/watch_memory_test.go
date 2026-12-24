package main

import (
	"os"
	"runtime/debug"
	"testing"
)

// resetCollectorPercent gives a test that starts a watch the runtime's default
// percentage and restores the previous one afterward: the setting belongs to
// the whole test process.
func resetCollectorPercent(t *testing.T) {
	t.Helper()
	before := debug.SetGCPercent(100)
	t.Cleanup(func() { debug.SetGCPercent(before) })
}

func TestWatchLowersCollectorHeadroom(t *testing.T) {
	t.Setenv("GOGC", "")
	if err := os.Unsetenv("GOGC"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("PATH", dir)
	resetCollectorPercent(t)
	// No project is here, so the watch stops before its first pass.
	if code := runSync([]string{"--watch"}); code != exitGeneral {
		t.Fatalf("exit %d", code)
	}
	if got := debug.SetGCPercent(100); got != watchGCPercent {
		t.Fatalf("collector percentage = %d, want %d", got, watchGCPercent)
	}
}
