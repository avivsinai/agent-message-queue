package main

import (
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/avivsinai/agent-message-queue/internal/semver"
)

const boardSelfRefreshIntroduction = "0.227.0"

func boardSelfRefreshCapable(runningVersion string) bool {
	running, runningOK := semver.Parse(runningVersion)
	introduced, introducedOK := semver.Parse(boardSelfRefreshIntroduction)
	return runningOK && introducedOK && semver.CompareCore(running, introduced) >= 0
}

// OlderPublisherNotice is the operator-facing one-line evidence about the
// writer of the loaded snapshot — distinct from the reader's freshly
// projected model. Versions that cannot be compared as releases produce
// no notice.
//
// When the publisher predates the reader, the line tells the operator
// the accessible truth about self-refresh:
//   - switch off: running watch refuses to take the newer installed
//     release on its own, so amq-board service restart is the explicit
//     restart command; the source that turned it off is named.
//   - switch on: the watch takes the newer installed release at its
//     next quiet moment; no action is required from the operator.
//
// self_refresh false or absent selects the one-time service-restart
// instruction; capability plus a live switch selects the automatic/off text.
// OlderPublisherNotice retains the prior two-state calling form for snapshots
// known to carry self-refresh evidence. Service and main pass the evidence.
func OlderPublisherNotice(publisher, reader string) string {
	return publisherNotice(publisher, reader, true)
}

// OlderPublisherNoticeWithCapability distinguishes old snapshot records,
// whose absent boolean means their publisher had no self-refresh mechanism.
func OlderPublisherNoticeWithCapability(publisher, reader string, capable bool) string {
	return publisherNotice(publisher, reader, capable)
}

func publisherNotice(publisher, reader string, capable bool) string {
	oldVersion, oldOK := semver.Parse(publisher)
	newVersion, newOK := semver.Parse(reader)
	if !oldOK || !newOK || semver.CompareCore(oldVersion, newVersion) >= 0 {
		return ""
	}
	if !capable {
		return fmt.Sprintf("published by amq-board %s, which predates self-refresh; run amq-board service restart once to move to %s", publisher, reader)
	}
	off, source := selfupgrade.NewKillSwitch(false, nil).Off()
	if off {
		return fmt.Sprintf("published by amq-board %s; installed is %s; self-refresh is off (%s); run amq-board service restart to move to %s", publisher, reader, source, reader)
	}
	return fmt.Sprintf("published by amq-board %s; the watch takes %s by itself at its next pass", publisher, reader)
}
