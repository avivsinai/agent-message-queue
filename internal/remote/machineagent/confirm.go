package machineagent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
)

// confirmWindow is how long the late-reply sweep waits for an uncertain
// final post to show on the relay before it tells the agent. It never sends
// the post itself: the machine server (amq-remote serve, machineRun.replay)
// sends the same signed event again while its outcome is unknown.
const confirmWindow = 10 * time.Minute

// unresolvedPost returns the event's uncertain marker while the sweep must
// still confirm it. ok is false once the agent was told, and for a marker
// with no signed event or from an older build (a timestamp line): those were
// reported when they were recorded. A marker that cannot be read comes back
// with no EventID, so the agent is told at once.
func (s *Agent) unresolvedPost(eventID string) (u uncertainPost, ok bool) {
	if _, err := os.Lstat(s.finalStatePath(eventID, finalPostReported)); err == nil {
		return u, false
	}
	raw, err := readSmallRegular(s.finalStatePath(eventID, finalPostUncertain))
	if err != nil {
		return uncertainPost{}, true
	}
	if json.Unmarshal(raw, &u) != nil || u.EventID == "" {
		return u, false
	}
	return u, true
}

// confirmUncertain looks up the signed event of one uncertain final post at
// now. Found makes the post accepted. Not found, or a failed lookup, waits
// for the next pass, with one log line; past confirmWindow the agent is
// told.
func (s *Agent) confirmUncertain(c *lateClaim, now time.Time) {
	u := *c.uncertain
	if u.EventID == "" {
		s.tellUnconfirmed(c.eventID, buzzop.Unknown, "its post state cannot be read")
		return
	}
	ctx, cancel := s.bound(context.Background())
	found, err := s.direct.Lookup(ctx, u.EventID)
	cancel()
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "machine agent: final post of event %s: lookup of event %s failed; waiting\n", c.eventID, u.EventID)
	case found:
		fmt.Fprintf(os.Stderr, "machine agent: final post of event %s: event %s found on the relay; accepted\n", c.eventID, u.EventID)
		if _, err := createExclusive(s.finalStatePath(c.eventID, finalPostAccepted), timestampLine()); err != nil {
			fmt.Fprintf(os.Stderr, "machine agent: final post of event %s: record its post state %s: %v\n", c.eventID, finalPostAccepted, err)
		}
		return
	default:
		fmt.Fprintf(os.Stderr, "machine agent: final post of event %s: event %s is not on the relay yet; waiting\n", c.eventID, u.EventID)
	}
	if now.Sub(u.At) >= confirmWindow {
		s.tellUnconfirmed(c.eventID, buzzop.Unknown, "not on the relay after "+confirmWindow.String())
	}
}

// tellUnconfirmed tells the agent once, under the reported marker, that its
// post of outcome is not confirmed. A why logs the reason with the ids; the
// post recorded uncertain (recordFinal) logged its own line.
func (s *Agent) tellUnconfirmed(eventID string, outcome buzzop.Outcome, why string) {
	won, err := createExclusive(s.finalStatePath(eventID, finalPostReported), timestampLine())
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "machine agent: final post of event %s: record its report: %v\n", eventID, err)
		return
	case !won:
		return
	}
	if why != "" {
		fmt.Fprintf(os.Stderr, "machine agent: final post of event %s is not confirmed (%s); the agent is told\n", eventID, why)
	}
	s.reportUncertain(eventID, outcome)
}
