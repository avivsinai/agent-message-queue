package loginservice

import "fmt"

// RunningImageMatches reports whether the manager-owned process still runs
// the installed image. It checks process identity again after the probe so a
// replacement during inspection never authorizes the old process.
func (u Unit) RunningImageMatches(installedExe string) (bool, error) {
	if installedExe == "" {
		return false, fmt.Errorf("installed executable is missing")
	}
	pid, ok := u.ProcessID()
	if !ok {
		return false, fmt.Errorf("running process identity is unavailable")
	}
	matched, err := processImageMatches(pid, installedExe)
	if err != nil {
		return false, err
	}
	current, ok := u.ProcessID()
	if !ok || current != pid {
		return false, fmt.Errorf("service process changed during image inspection")
	}
	return matched, nil
}

// RunningImageVersion reads the embedded release from the manager-owned
// process image. It never executes the image and revalidates the PID after
// reading so a replacement cannot supply the running version.
func (u Unit) RunningImageVersion() (string, error) {
	pid, ok := u.ProcessID()
	if !ok {
		return "", fmt.Errorf("running process identity is unavailable")
	}
	version, err := processImageVersion(pid)
	if err != nil {
		return "", err
	}
	current, ok := u.ProcessID()
	if !ok || current != pid {
		return "", fmt.Errorf("service process changed during version inspection")
	}
	return version, nil
}
