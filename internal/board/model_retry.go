package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

var modelRetryBackoff = []time.Duration{
	2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute,
}

const modelRetryInterval = 30 * time.Minute

type modelRetryKey struct {
	Session      string `json:"session"`
	Handle       string `json:"handle"`
	Conversation string `json:"conversation"`
}

type modelRetry struct {
	modelRetryKey
	// The reservation, including its next backoff base, is durable before send.
	Attempts int       `json:"attempts"`
	SentAt   time.Time `json:"sent_at,omitzero"`
	// ErrorAt is the identity of the failure reserved before sending.
	ErrorAt time.Time `json:"error_at,omitzero"`
	// Submitted distinguishes a completed CLI call from its uncertain result.
	Submitted bool      `json:"submitted,omitempty"`
	PendingAt time.Time `json:"pending_at,omitzero"`
	CheckAt   time.Time `json:"check_at,omitzero"`
	Checks    int       `json:"checks,omitempty"`
	Retry     bool      `json:"retry,omitempty"`
}

const (
	modelRetryObservationBase = 3 * time.Minute
	modelRetryUncertainLimit  = 4
)

func modelRetryObservationDelay(checks int) time.Duration {
	return modelRetryObservationBase * (1 << min(checks, 3))
}

// A reservation from before deadline persistence still has its send time.
// Treat its first observation window conservatively across upgrade/restart.
func modelRetryCheckAt(record modelRetry) time.Time {
	if !record.CheckAt.IsZero() {
		return record.CheckAt
	}
	return record.SentAt.Add(modelRetryObservationDelay(record.Checks + 1))
}

type modelRetrySet struct {
	Sent []modelRetry `json:"sent"`
}

func (s Store) readModelRetries() (map[modelRetryKey]modelRetry, error) {
	raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, "model-retries.json"), 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		return map[modelRetryKey]modelRetry{}, nil
	}
	if err != nil {
		return nil, err
	}
	var doc modelRetrySet
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("model retry state: %w", err)
	}
	set := make(map[modelRetryKey]modelRetry, len(doc.Sent))
	for _, record := range doc.Sent {
		if fsq.ValidateHandle(record.Session) != nil && record.Session != "" || fsq.ValidateHandle(record.Handle) != nil || strings.ContainsAny(record.Conversation, "/\x00") || record.Conversation == "" || record.Attempts < 1 || record.SentAt.IsZero() {
			return nil, errors.New("model retry state has an invalid attempt")
		}
		if _, duplicate := set[record.modelRetryKey]; duplicate {
			return nil, errors.New("model retry state has a duplicate attempt")
		}
		set[record.modelRetryKey] = record
	}
	return set, nil
}

func (s Store) writeModelRetries(set map[modelRetryKey]modelRetry) error {
	entries := make([]modelRetry, 0, len(set))
	for _, record := range set {
		entries = append(entries, record)
	}
	slices.SortFunc(entries, func(a, b modelRetry) int {
		if d := strings.Compare(a.Session, b.Session); d != 0 {
			return d
		}
		if d := strings.Compare(a.Handle, b.Handle); d != 0 {
			return d
		}
		return strings.Compare(a.Conversation, b.Conversation)
	})
	raw, err := json.MarshalIndent(modelRetrySet{Sent: entries}, "", "  ")
	if err != nil {
		return err
	}
	if _, err := s.writeFile("model-retries.json", append(raw, '\n'), 0o600); err != nil {
		return fmt.Errorf("write model retries: %w", err)
	}
	return nil
}

func nextModelRetry(record modelRetry, found bool, stopAt, now time.Time) bool {
	if found && (now.Before(record.SentAt) || !record.PendingAt.IsZero() && (record.Checks >= modelRetryUncertainLimit || now.Before(modelRetryCheckAt(record)))) {
		return false
	}
	attempts, since := 0, stopAt
	if found {
		attempts, since = record.Attempts, record.SentAt
	}
	delay := modelRetryInterval
	if attempts < len(modelRetryBackoff) {
		delay = modelRetryBackoff[attempts]
	}
	return !now.Before(since.Add(delay))
}

// A peer's completed turn can shorten backoff only for a failure it postdates.
// Reconciliation of an uncertain send keeps its own schedule.
func peerCompletedAfterFailure(stations []Station, problem Problem, previous modelRetry, now time.Time) bool {
	stop := problem.modelStop
	if stop.Model == "" || stop.At.IsZero() || !previous.PendingAt.IsZero() {
		return false
	}
	since := later(stop.At, previous.SentAt)
	return slices.ContainsFunc(stations, func(peer Station) bool {
		outcome := peer.ModelStop
		return peer.Session == problem.Session && peer.Handle != problem.Handle &&
			outcome.Completed && outcome.Model == stop.Model && outcome.At.After(since) && !outcome.At.After(now)
	})
}

func modelRetryBusy(st Station) bool {
	if st.DoorbellDelivery == nil {
		return false
	}
	switch st.DoorbellDelivery.State {
	case "queued", "claimed", "turn_running":
		return true
	}
	return false
}

// retryModelErrors rings the ordinary wake doorbell with one status message.
// A completed send is persisted inbox delivery, not a wake acknowledgment.
// Reservations precede the CLI and preserve 2,4,8,16,30-minute intervals.
// Uncertain sends get bounded reconciliation; an affirmative completion or
// terminal stop clears state. No harness process is restarted.
func retryModelErrors(ctx context.Context, plan NotifyPlan, model Model, problems []Problem, failures []error) []error {
	retries, err := plan.Store.readModelRetries()
	if err != nil {
		return append(failures, err)
	}
	now := time.Now()
	if plan.Now != nil {
		now = plan.Now()
	}
	// Intermediate rows hide the final provider error before a turn ends.
	// Keep the saved backoff until a verified completion, a terminal stop,
	// or a concrete conversation replacement clears it.
	active := map[modelRetryKey]bool{}
	incomplete := slices.ContainsFunc(problems, func(problem Problem) bool { return problem.Kind == ProblemSourceFailed })
	for key := range retries {
		idx := slices.IndexFunc(model.Stations, func(st Station) bool {
			return st.Session == key.Session && st.Handle == key.Handle
		})
		if idx < 0 {
			// A degraded source can omit the seat. Absence from this snapshot
			// is not affirmative completion of its persisted conversation.
			if incomplete {
				active[key] = true
			}
			continue
		}
		stop := model.Stations[idx].ModelStop
		switch {
		case stop.Completed, stop.SessionID != "" && stop.Detail != "" && !stop.Retry, stop.SessionID != "" && stop.SessionID != key.Conversation:
			continue
		default:
			active[key] = true
		}
	}
	for _, problem := range problems {
		if problem.Kind != ProblemSeatModelError || !problem.modelStop.Retry || problem.ambiguousSession || slices.Contains(plan.Recipients, problem.Handle) {
			continue
		}
		recipients, targeted := plan.readySeatRecipients(problem)
		if !targeted || len(recipients) != 1 {
			continue
		}
		idx := slices.IndexFunc(model.Stations, func(st Station) bool {
			return st.Session == problem.Session && st.Handle == problem.Handle
		})
		if idx < 0 || modelRetryBusy(model.Stations[idx]) {
			continue
		}
		key := modelRetryKey{Session: problem.Session, Handle: problem.Handle, Conversation: problem.modelStop.SessionID}
		if key.Conversation == "" {
			continue
		}
		active[key] = true
		previous, exists := retries[key]
		if exists && !previous.Retry {
			// A reprojected old notice has no authority to schedule a wake.
			continue
		}
		uncertain := exists && !previous.PendingAt.IsZero()
		if uncertain {
			previous.CheckAt = modelRetryCheckAt(previous)
			// A later drain is affirmative evidence for the possible old CLI
			// commit. Resolve the uncertainty without injecting again.
			if model.Stations[idx].lastReadAt.After(previous.SentAt) {
				previous.PendingAt = time.Time{}
				previous.Checks = 0
				previous.Submitted = true
				uncertain = false
			} else if previous.Checks >= modelRetryUncertainLimit || now.Before(previous.CheckAt) {
				if !nextModelRetry(previous, exists, problem.modelStop.At, now) || !problem.modelStop.At.After(previous.ErrorAt) {
					retries[key] = previous
					continue
				}
				// Newer evidence is not clearer about the previous ambiguous send.
				// Only a due newer failure schedules another bounded attempt.
				uncertain = false
				previous.PendingAt = time.Time{}
			}
		}
		if previous.Submitted {
			previous.PendingAt = time.Time{}
		}
		if !uncertain {
			newFailure := !exists || problem.modelStop.At.After(previous.ErrorAt)
			due := nextModelRetry(previous, exists, problem.modelStop.At, now) ||
				peerCompletedAfterFailure(model.Stations, problem, previous, now)
			if !newFailure || !due {
				if exists {
					retries[key] = previous
				}
				continue
			}
		}
		// Reserve the next attempt before running send. A crash still loses
		// this lock if its write fails: Notify retains that error for the lead.
		reservation := previous
		reservation.modelRetryKey = key
		reservation.Retry = true
		reservation.ErrorAt = problem.modelStop.At
		reservation.Attempts++
		reservation.SentAt = now
		reservation.PendingAt = now
		reservation.Checks++
		reservation.CheckAt = now.Add(modelRetryObservationDelay(reservation.Checks))
		reservation.Submitted = false
		retries[key] = reservation
		if err := plan.Store.writeModelRetries(retries); err != nil {
			delete(retries, key)
			failures = append(failures, err)
			continue
		}
		if err := notifyModelRetry(ctx, plan, recipients[0]); err != nil {
			retries[key] = reservation
			failures = append(failures, err)
			continue
		}
		reservation.PendingAt = time.Time{}
		reservation.Submitted = true
		reservation.Checks = 0
		reservation.CheckAt = time.Time{}
		retries[key] = reservation
	}
	changed := false
	for key := range retries {
		if !active[key] {
			delete(retries, key)
			changed = true
		}
	}
	if changed || len(retries) > 0 {
		if err := plan.Store.writeModelRetries(retries); err != nil {
			failures = append(failures, err)
		}
	}
	return failures
}

func notifyModelRetry(ctx context.Context, plan NotifyPlan, recipient string) error {
	in, ok := plan.Env.Run.(InputRunner)
	if !ok {
		return errors.New("model retry runner does not support stdin")
	}
	argv := []string{"amq", "send", "--me", plan.Sender, "--to", recipient,
		"--kind", "status", "--labels", "floor,model-retry", "--notify", "wake", "--subject", "Floor: model connection retry", "--body", "-"}
	// The seat must continue its work now; a passive message would not ring it.
	_, err := in.WithInput(strings.NewReader("The last turn ended on a model connection error. Continue your current work and drain your inbox.")).Run(ctx, plan.Env.Dir, argv)
	if err != nil {
		return fmt.Errorf("model retry to %s: %w", recipient, err)
	}
	return nil
}
