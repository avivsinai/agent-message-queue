//go:build darwin

package cli

func codexStableRolloutHolder(pid int, before wakeProcessInfo) (bool, error) {
	after := inspectCodexNamingProcess(pid)
	if !after.Running && after.InspectError == nil {
		return false, nil
	}
	if after.InspectError == nil && after.StartToken != "" && after.BootID != "" &&
		(after.StartToken != before.StartToken || after.BootID != before.BootID) {
		return false, nil
	}
	if after.InspectError != nil || after.StartToken == "" || after.BootID == "" {
		return false, errCodexThreadNotReady
	}
	return true, nil
}
