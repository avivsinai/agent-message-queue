package main

import (
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/avivsinai/agent-message-queue/internal/semver"
)

// OlderPublisherNotice is the operator-facing one-line evidence about the
// writer of the loaded snapshot — distinct from the reader's freshly
// projected model. Versions that cannot be compared as releases produce
// no notice.
//
// When the publisher predates the reader, the line tells the operator
// the accessible truth about self-refresh:
//   - switch off: running watch refuses to take the newer installed
//     release on its own, so amq-board service install is the explicit
//     restart command; the source that turned it off is named.
//   - switch on: the watch takes the newer installed release at its
//     next quiet moment; no action is required from the operator.
//
// The switch is read through selfupgrade.NewKillSwitch(false, nil) so
// the fields the controller would use at a live safe point reflect the
// same truth the operator reads here. No knob, no exported state file
// beyond the contract.
func OlderPublisherNotice(publisher, reader string) string {
	oldVersion, oldOK := semver.Parse(publisher)
	newVersion, newOK := semver.Parse(reader)
	if !oldOK || !newOK || semver.CompareCore(oldVersion, newVersion) >= 0 {
		return ""
	}
	switchTerminal := fmt.Sprintf("the watch runs %s; installed is %s", publisher, reader)
	off, source := selfupgrade.NewKillSwitch(false, nil).Off()
	if off {
		return fmt.Sprintf("%s; self-refresh is off (%s); run amq-board service install to move to %s.",
			switchTerminal, source, reader)
	}
	return fmt.Sprintf("%s; the watch takes %s by itself at its next quiet moment.",
		switchTerminal, reader)
}
