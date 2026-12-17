package loginservice

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
)

func managerOutputForPID(pid int) (string, error) {
	if runtime.GOOS == "darwin" {
		return fmt.Sprintf("\tstate = running\n\tpid = %d\n", pid), nil
	}
	return strconv.Itoa(pid) + "\n", nil
}

func TestRunningImageMatchesCurrentProcess(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix process image probe")
	}
	previous := RunOutput
	t.Cleanup(func() { RunOutput = previous })
	calls := 0
	RunOutput = func(string, ...string) (string, error) {
		calls++
		return managerOutputForPID(os.Getpid())
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	u := Unit{Label: "example", Name: "example.service"}
	matched, err := u.RunningImageMatches(exe)
	if err != nil || !matched {
		t.Fatalf("current process image matched = %v, %v", matched, err)
	}
	if calls != 2 {
		t.Fatalf("manager PID reads = %d, want one before and one after the probe", calls)
	}
	other := filepath.Join(t.TempDir(), "other-amq-board")
	if err := os.WriteFile(other, []byte("not the running image"), 0o700); err != nil {
		t.Fatal(err)
	}
	matched, err = u.RunningImageMatches(other)
	if err != nil || matched {
		t.Fatalf("different image matched = %v, %v", matched, err)
	}
}

func TestRunningImageFailsClosed(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix process image probe")
	}
	previous := RunOutput
	t.Cleanup(func() { RunOutput = previous })
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	u := Unit{Label: "example", Name: "example.service"}
	for _, tc := range []struct {
		name string
		pid  int
	}{
		{name: "manager error"},
		{name: "dead process", pid: 99999999},
	} {
		t.Run(tc.name, func(t *testing.T) {
			RunOutput = func(string, ...string) (string, error) {
				if tc.name == "manager error" {
					return "", errors.New("manager unavailable")
				}
				return managerOutputForPID(tc.pid)
			}
			matched, err := u.RunningImageMatches(exe)
			if err == nil || matched {
				t.Fatalf("unverified image matched = %v, %v", matched, err)
			}
		})
	}
}

func TestRunningImageRejectsPIDChange(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix process image probe")
	}
	previous := RunOutput
	t.Cleanup(func() { RunOutput = previous })
	calls := 0
	RunOutput = func(string, ...string) (string, error) {
		calls++
		return managerOutputForPID(os.Getpid() + calls - 1)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	u := Unit{Label: "example", Name: "example.service"}
	matched, err := u.RunningImageMatches(exe)
	if err == nil || matched {
		t.Fatalf("PID change matched = %v, %v", matched, err)
	}
}
