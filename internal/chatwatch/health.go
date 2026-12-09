package chatwatch

import (
	"errors"
	"hash/fnv"
	"sort"
	"strings"
	"time"
)

const (
	defaultPollInterval = 3 * time.Minute
	minimumBackoff      = time.Minute
	maximumBackoff      = 30 * time.Minute
	outageAlertDelay    = 2 * time.Hour
)

var errorKinds = map[string]bool{
	"": true, "invalid_request": true, "invalid_response": true,
	"reader_not_configured": true, "reader_not_installed": true, "reader_failed": true,
	"read_timeout": true, "sign_in_required": true, "busy": true,
	"delivery_failed": true, "route_unavailable": true, "config_unavailable": true,
}

func errorKind(err error) string {
	var readErr *ReadError
	if errors.As(err, &readErr) && errorKinds[readErr.Kind] && readErr.Kind != "" {
		return readErr.Kind
	}
	return "reader_failed"
}

type groupResult struct {
	Failed     bool
	Reason     string
	RetryAfter time.Duration
	Detail     string
}

type healthNotice struct {
	Subject string
	Body    string
}

// ApplyHealth owns one alert and one recovery attempt for each conversation
// group. Backoff and health share the same locked record, so unrelated groups
// keep polling. An alert attempt is dated whether or not delivery succeeds;
// that prevents a retained or uncertain result from spamming every pass.
func (r Registry) ApplyHealth(outcomes map[string]groupResult, interval time.Duration, at time.Time, notify func(healthNotice) (string, error)) error {
	return r.update(func(state *State) error {
		active := make(map[string]bool)
		for _, w := range state.Watches {
			active[groupKey(w)] = true
		}
		for group := range state.Reads {
			if !active[group] {
				delete(state.Reads, group)
			}
		}

		groups := make([]string, 0, len(outcomes))
		for group := range outcomes {
			groups = append(groups, group)
		}
		sort.Strings(groups)
		for _, group := range groups {
			result := outcomes[group]
			if !active[group] {
				delete(state.Reads, group)
				continue
			}
			entry := state.Reads[group]
			if result.Failed {
				if entry.Outage == nil || !entry.Outage.RecoveredAt.IsZero() {
					entry.Outage = &Outage{Since: at.UTC()}
				}
				if entry.Failures < 64 {
					entry.Failures++
				}
				entry.Reason = result.Reason
				entry.NextAt = at.Add(nextReadDelay(group, entry.Failures, interval, result.RetryAfter))
				state.Reads[group] = entry
				continue
			}

			// A healthy read has no backoff. Keep a previously notified outage
			// until its one recovery attempt is done. A cancelled pass leaves
			// that recovery pending without claiming a notification happened.
			if entry.Outage == nil || entry.Outage.NotifiedAt.IsZero() {
				delete(state.Reads, group)
				continue
			}
			entry.Failures = 0
			entry.Reason = ""
			entry.NextAt = time.Time{}
			if !entry.Outage.RecoveredAt.IsZero() || notify == nil {
				state.Reads[group] = entry
				continue
			}
			id, err := notify(healthNotice{
				Subject: "Chat watcher recovered",
				Body:    "Chat watcher recovered for " + groupLabel(group) + ". A watched read and any required notice delivery succeeded. No reply content is included in this notice.",
			})
			entry.Outage.RecoveredAt = at.UTC()
			entry.Outage.LastMessageID = id
			entry.Outage.LastError = ""
			if err != nil {
				entry.Outage.LastError = "delivery_failed"
			}
			state.Reads[group] = entry
		}

		groups = groups[:0]
		for group := range state.Reads {
			groups = append(groups, group)
		}
		sort.Strings(groups)
		for _, group := range groups {
			entry := state.Reads[group]
			outage := entry.Outage
			if notify == nil || outage == nil || !outage.NotifiedAt.IsZero() || !outage.RecoveredAt.IsZero() ||
				at.Sub(outage.Since) < outageAlertDelay {
				continue
			}
			outage.NotifiedAt = at.UTC()
			id, err := notify(healthNotice{
				Subject: "Chat watcher needs attention",
				Body: "Chat watcher has failed to read " + groupLabel(group) + " continuously for at least two hours. " +
					"Current status: " + entry.Reason + ". Run amq-chatwatch list for cursors and retry times. " +
					"If authentication is required, use the configured reader's own sign-in flow. No replies or credentials are included in this notice.",
			})
			outage.LastMessageID = id
			outage.LastError = ""
			if err != nil {
				outage.LastError = "delivery_failed"
			}
			state.Reads[group] = entry
		}
		return nil
	})
}

func groupLabel(group string) string {
	conversation, thread, _ := strings.Cut(group, "/")
	if thread == "" {
		return "conversation " + conversation
	}
	return "conversation " + conversation + ", thread " + thread
}

func nextReadDelay(group string, failures int, base, retry time.Duration) time.Duration {
	if base <= 0 {
		base = defaultPollInterval
	}
	if failures < 1 {
		failures = 1
	}
	if failures > 4 {
		failures = 4
	}
	delay := base * time.Duration(1<<(failures-1))
	h := fnv.New64a()
	_, _ = h.Write([]byte(group))
	_, _ = h.Write([]byte{byte(failures)})
	jitter := time.Duration(h.Sum64() % uint64(base/4+1))
	delay += jitter
	if delay > maximumBackoff {
		delay = maximumBackoff
	}
	// Provider retry-after is authoritative, including beyond the local cap.
	if retry > delay {
		delay = retry
	}
	if delay < minimumBackoff {
		delay = minimumBackoff
	}
	return delay
}
