package main

import (
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/semver"
)

// OlderPublisherNotice is display-only evidence about the writer of the
// loaded snapshot, not the reader's freshly projected model version. Versions
// that cannot be compared as releases produce no notice.
func OlderPublisherNotice(publisher, reader string) string {
	oldVersion, oldOK := semver.Parse(publisher)
	newVersion, newOK := semver.Parse(reader)
	if !oldOK || !newOK || semver.CompareCore(oldVersion, newVersion) >= 0 {
		return ""
	}
	return fmt.Sprintf("published by amq-board %s; this is %s. Restart the watch (amq-board sync --watch), or run amq-board service install again, to publish with %s.", publisher, reader, reader)
}
