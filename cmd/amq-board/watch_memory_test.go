package main

import (
	"os"
	"runtime/debug"
	"testing"
)

func TestConfigureWatchMemoryLimit(t *testing.T) {
	previous := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(previous) })
	const existingLimit = int64(80 << 20)
	for _, tc := range []struct {
		name string
		env  string
		set  bool
		want int64
	}{
		{name: "default", want: 50 << 20},
		{name: "environment wins", env: "80MiB", set: true, want: existingLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			debug.SetMemoryLimit(existingLimit)
			value, present := os.LookupEnv("GOMEMLIMIT")
			t.Cleanup(func() {
				if present {
					_ = os.Setenv("GOMEMLIMIT", value)
				} else {
					_ = os.Unsetenv("GOMEMLIMIT")
				}
			})
			if tc.set {
				t.Setenv("GOMEMLIMIT", tc.env)
			} else if err := os.Unsetenv("GOMEMLIMIT"); err != nil {
				t.Fatal(err)
			}
			restore := configureWatchMemoryLimit()
			if got := debug.SetMemoryLimit(-1); got != tc.want {
				t.Fatalf("memory limit = %d, want %d", got, tc.want)
			}
			restore()
			if got := debug.SetMemoryLimit(-1); got != existingLimit {
				t.Fatalf("restored memory limit = %d, want %d", got, existingLimit)
			}
		})
	}
}
