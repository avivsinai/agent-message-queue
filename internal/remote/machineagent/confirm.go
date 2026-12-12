package machineagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
)

// confirmWindow is how long the late-reply sweep waits for an uncertain
// final post to show on the relay before it tells the agent. It never sends
// the post itself: the machine server (amq-remote serve, machineRun.replay)
// sends the same signed event again while its outcome is unknown.
const confirmWindow = 10 * time.Minute

// uncertainHorizon is how long the sweep keeps an uncertain final post's
// claim: a late reply posted at lateReplyHorizon still gets its
// confirmWindow, with one more window of margin for the passes.
const uncertainHorizon = lateReplyHorizon + 2*confirmWindow

// unresolvedPost returns the event's uncertain marker until the agent was
// told (the reported marker). A marker with no signed event to look up comes
// back with no EventID, so the agent is told at once: one whose report did
// not run (a crash after recordFinal), or one that cannot be read or
// decoded. ok is false for an older build's marker, a timestamp line: its
// post has no event id to look up, and machineRun.replay has sent it again
// since.
func (s *Agent) unresolvedPost(eventID string) (u uncertainPost, ok bool) {
	if _, err := os.Lstat(s.finalStatePath(eventID, finalPostReported)); err == nil {
		return u, false
	}
	raw, err := readSmallRegular(s.finalStatePath(eventID, finalPostUncertain))
	if err != nil {
		return uncertainPost{}, true
	}
	if json.Unmarshal(raw, &u) != nil {
		_, terr := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(raw)))
		return uncertainPost{}, terr != nil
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
		outcome := u.Outcome
		if outcome == "" {
			outcome = buzzop.Unknown
		}
		s.tellUnconfirmed(c.eventID, outcome, "no signed event to look up")
		return
	}
	ctx, cancel := s.bound(context.Background())
	found, err := s.direct.Lookup(ctx, u.EventID)
	cancel()
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "machine agent: final post of event %s: lookup of event %s failed (cause=%s); waiting\n", c.eventID, u.EventID, lookupCause(err))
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

// lookupCause is the class of a failed lookup for the log; the error's text
// can carry the relay's own words.
func lookupCause(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, buzzop.ErrNoConnection):
		return "no_connection"
	default:
		return "read_failed"
	}
}

// tellUnconfirmed tells the agent once, under the reported marker, that its
// post of outcome is not confirmed. A why logs the reason with the ids; the
// post recorded uncertain (recordFinal) logged its own line.
func (s *Agent) tellUnconfirmed(eventID string, outcome buzzop.Outcome, why string) {
	won, err := createExclusive(s.finalStatePath(eventID, finalPostReported), timestampLine())
	if err != nil {
		// A marker created but not synced still guards: tell once now.
		fmt.Fprintf(os.Stderr, "machine agent: final post of event %s: record its report: %v\n", eventID, err)
	}
	if !won {
		return
	}
	if why != "" {
		fmt.Fprintf(os.Stderr, "machine agent: final post of event %s is not confirmed (%s); the agent is told\n", eventID, why)
	}
	s.reportUncertain(eventID, outcome)
}
