//go:build windows

package cli

func execTeamBoardCompanion(string, []string) error {
	return ActionRequiredError("amq team new and team defaults are not supported on Windows")
}
