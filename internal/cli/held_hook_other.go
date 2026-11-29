//go:build !(darwin || linux)

package cli

import "os"

func withoutSubmittedHeldMail(_, _ string, pending []coopStopMessage) []coopStopMessage {
	return pending
}

func heldHookUncertainty(string, string) string { return "" }

func (cfg *wakeConfig) offerHeldHook(wakeDialogHoldCause, map[string]os.FileInfo) error { return nil }
func (cfg *wakeConfig) finishHeldHook() error                                           { return nil }
func claimMainStopMail(string, string, string, []coopStopMessage) bool                  { return false }
