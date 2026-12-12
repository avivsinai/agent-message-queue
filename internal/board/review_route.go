package board

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

var reviewCommitID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// Only the notifier for the configured session can establish this route.
func (plan NotifyPlan) reviewRecipient(m Model, repo string) string {
	session, reviewer, ok := strings.Cut(plan.Config.ReviewRoutes[repo], "/")
	if !ok || session != plan.Session || reviewer == plan.Sender {
		return ""
	}
	amqDegraded := false
	for _, name := range []string{"github", "amq", "beads"} {
		idx := slices.IndexFunc(m.Sources, func(s SourceView) bool { return s.Name == name })
		if idx < 0 {
			return ""
		}
		s := m.Sources[idx]
		if s.ReadFailed {
			return ""
		}
		switch {
		case s.Status == StatusOK:
		case name == "beads" && s.Status == StatusDisabled:
		case name == "amq" && s.Status == StatusDegraded:
			amqDegraded = true
		default:
			return ""
		}
	}
	seen := 0
	for _, entry := range plan.Roster {
		if entry.Handle == reviewer && entry.Session == session && entry.ValidHandle && !entry.Human {
			seen++
		}
	}
	if seen != 1 {
		return ""
	}
	for _, st := range m.Stations {
		if st.Session != session || st.Handle != reviewer {
			continue
		}
		if amqDegraded && !st.Counted {
			return ""
		}
		if st.State == StationQuiet || st.State == StationWorking || st.State == StationNotMeasured && st.Wake.Live {
			return reviewer
		}
	}
	return ""
}

func (pr radarPR) reviewThread() string {
	return fmt.Sprintf("review/%s/%d", pr.repo, pr.number)
}

// reviewHistory reads the recipient's two inboxes, new before cur so a
// concurrent drain cannot hide a request. A published header can supply
// immutable context, but the snapshot alone cannot prove an empty inbox.
func (plan NotifyPlan) reviewHistory(ctx context.Context, state Snapshot, pr radarPR, reviewer string) (present bool, previous string, err error) {
	headers := map[string]Message{}
	for key, msg := range state.Messages {
		if msg.Kind != "review_request" || !slices.Contains(msg.To, reviewer) {
			continue
		}
		if session, ok := rootOf(msg, reviewer, nil); ok && session == plan.Session {
			headers[msg.ID] = state.messageEnvelope(key)
		}
	}
	var newest time.Time
	previous = pr.previousReview
	if pr.previousReviewURL != "" {
		previous += " (" + pr.previousReviewURL + ")"
	}
	inspect := func(msg Message) error {
		h, _ := msg.Context["handoff"].(map[string]any)
		commit, _ := h["commit"].(string)
		if !reviewCommitID.MatchString(commit) {
			return nil
		}
		url, _ := h["pull_request"].(string)
		if url != pr.url && (url != "" || commit != pr.head) {
			return nil
		}
		if msg.ContextError != "" {
			return fmt.Errorf("ambiguous context on review request %s", msg.ID)
		}
		if commit == pr.head {
			if url == "" && msg.Thread != pr.reviewThread() {
				return fmt.Errorf("review request %s already names this commit without a PR identity", msg.ID)
			}
			present = true
		} else if created, ok := messageTime(msg); ok && created.After(newest) && (pr.previousReview == "" || commit == pr.previousReview) {
			newest = created
			previous = fmt.Sprintf("%s (AMQ request %s)", commit, msg.ID)
		}
		return nil
	}
	missing := map[string][]string{}
	seen := map[string]bool{}
	for _, box := range []string{"--new", "--cur"} {
		raw, err := plan.Env.Run.Run(ctx, plan.Env.Dir, []string{"amq", "list", "--me", reviewer, box, "--kind", "review_request", "--json"})
		if err != nil {
			return false, "", err
		}
		var listed []struct{ ID, Thread string }
		if err := json.Unmarshal(raw, &listed); err != nil {
			return false, "", err
		}
		for _, row := range listed {
			if seen[row.ID] {
				continue
			}
			seen[row.ID] = true
			if msg, ok := headers[row.ID]; ok && msg.Thread == row.Thread {
				if err := inspect(msg); err != nil {
					return false, "", err
				}
			} else {
				missing[row.Thread] = append(missing[row.Thread], row.ID)
			}
		}
	}
	for name, ids := range missing {
		// Named lookups read only the newly observed headers in this thread.
		for batch := range slices.Chunk(ids, 50) {
			raw, err := plan.Env.Run.Run(ctx, plan.Env.Dir, []string{"amq", "thread", "--agents", reviewer, "--id", name, "--message-ids", strings.Join(batch, ","), "--json"})
			if err != nil {
				return false, "", err
			}
			var entries []Message
			if err := json.Unmarshal(raw, &entries); err != nil {
				return false, "", err
			}
			if len(entries) != len(batch) {
				return false, "", fmt.Errorf("review thread %q changed during lookup", name)
			}
			for _, msg := range entries {
				if msg.Thread != name || msg.Kind != "review_request" || !slices.Contains(msg.To, reviewer) || !slices.Contains(batch, msg.ID) {
					return false, "", fmt.Errorf("unexpected review header in thread %q", name)
				}
				if err := inspect(msg); err != nil {
					return false, "", err
				}
			}
		}
	}
	return present, previous, nil
}

func reviewRequestBody(pr radarPR, previous string) string {
	body := fmt.Sprintf("Review %s#%d at commit %s. PR: %s", pr.repo, pr.number, pr.head, pr.url)
	if previous != "" {
		body += "\nPrevious review candidate: " + previous
	}
	if reviewCommitID.MatchString(pr.previousReview) && pr.previousReview != pr.head &&
		reviewCommitID.MatchString(pr.head) &&
		strings.EqualFold(pr.url, fmt.Sprintf("https://github.com/%s/pull/%d", pr.repo, pr.number)) {
		body += fmt.Sprintf("\nChanges since last review (includes base changes): https://github.com/%s/compare/%s...%s", pr.repo, pr.previousReview, pr.head)
	}
	return body
}

// The durable reservation precedes dispatch, so a second notifier cannot start
// another send while the first notifier's subprocess might still deliver.
// Recipient-side history can prove an interrupted send, even before a sync.
func (plan NotifyPlan) deliverReview(ctx context.Context, state Snapshot, pr radarPR, reviewer string, pair deliveredEntry, delivered map[deliveredEntry]time.Time, origins map[deliveredEntry]deliveredEntry, now time.Time) error {
	stamp, reserved := delivered[pair]
	if reserved && !stamp.IsZero() {
		return nil
	}
	found, previous, err := plan.reviewHistory(ctx, state, pr, reviewer)
	if err != nil {
		return fmt.Errorf("check review delivery to %s: %w", reviewer, err)
	}
	if !found {
		if reserved {
			return fmt.Errorf("review delivery for %s to %s is indeterminate; inspect the review thread", pr.url, reviewer)
		}
		in, ok := plan.Env.Run.(InputRunner)
		if !ok {
			return fmt.Errorf("review notification runner does not support stdin")
		}
		delivered[pair] = time.Time{}
		if err := plan.Store.writeDelivered(delivered, origins); err != nil {
			delete(delivered, pair)
			return err
		}
		body := reviewRequestBody(pr, previous)
		data, _ := json.Marshal(map[string]any{"handoff": map[string]string{"commit": pr.head, "reviewer": reviewer + "@" + plan.Session, "pull_request": pr.url}})
		argv := []string{"amq", "send", "--me", plan.Sender, "--to", reviewer, "--strict", "--kind", "review_request", "--thread", pr.reviewThread(), "--context", string(data), "--subject", fmt.Sprintf("Review %s#%d at %.12s", pr.repo, pr.number, pr.head), "--body", "-", "--json"}
		raw, err := in.WithInput(strings.NewReader(body)).Run(ctx, plan.Env.Dir, argv)
		if err != nil {
			return fmt.Errorf("review dispatch to %s: %w", reviewer, err)
		}
		var sent struct {
			ID, Thread string
			To         []string
			Outbox     struct{ Written bool }
		}
		if json.Unmarshal(raw, &sent) != nil || sent.ID == "" || sent.Thread != pr.reviewThread() || !slices.Equal(sent.To, []string{reviewer}) || !sent.Outbox.Written {
			return fmt.Errorf("review delivery to %s is unconfirmed", reviewer)
		}
	}
	delivered[pair] = now
	return plan.Store.writeDelivered(delivered, origins)
}
