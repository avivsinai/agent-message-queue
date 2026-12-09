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
	Attempts int       `json:"attempts"`
	SentAt   time.Time `json:"sent_at,omitzero"`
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
	if found && now.Before(record.SentAt) {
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
// A completed send is one attempt even if the wake is still busy: its own
// queue and input guards own delivery. A later transcript event removes the
// problem and prunes the attempt record. No harness process is restarted.
func retryModelErrors(ctx context.Context, plan NotifyPlan, model Model, problems []Problem, failures []error) []error {
	retries, err := plan.Store.readModelRetries()
	if err != nil {
		return append(failures, err)
	}
	active := map[modelRetryKey]bool{}
	// A conversation clears its old state before any error in the new one.
	for _, station := range model.Stations {
		if station.ModelStop.Retry && station.ModelStop.SessionID != "" {
			active[modelRetryKey{Session: station.Session, Handle: station.Handle, Conversation: station.ModelStop.SessionID}] = true
		}
	}
	now := time.Now()
	if plan.Now != nil {
		now = plan.Now()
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
		conversation := model.Stations[idx].ModelStop.SessionID
		if conversation == "" {
			continue
		}
		key := modelRetryKey{Session: problem.Session, Handle: problem.Handle, Conversation: conversation}
		active[key] = true
		previous, exists := retries[key]
		if !nextModelRetry(previous, exists, problem.modelStop.At, now) {
			continue
		}
		if err := notifyModelRetry(ctx, plan, recipients[0]); err != nil {
			failures = append(failures, err)
			continue
		}
		retries[key] = modelRetry{modelRetryKey: key, Attempts: previous.Attempts + 1, SentAt: now}
		if err := plan.Store.writeModelRetries(retries); err != nil {
			failures = append(failures, err)
		}
	}
	changed := false
	for key := range retries {
		if !active[key] {
			delete(retries, key)
			changed = true
		}
	}
	if changed {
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
		"--kind", "status", "--labels", "floor,model-retry", "--subject", "Floor: model connection retry", "--body", "-"}
	// Keep the send's wake default. A passive message would not ring the seat.
	_, err := in.WithInput(strings.NewReader("The last turn ended on a model connection error. Continue your current work and drain your inbox.")).Run(ctx, plan.Env.Dir, argv)
	if err != nil {
		return fmt.Errorf("model retry to %s: %w", recipient, err)
	}
	return nil
}
