package dispatch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Beads runs in the current project. A missing card is ordinary in auto mode.
type Beads struct {
	Run      func([]string) ([]byte, error)
	Required bool
}

func (b Beads) Resolve(item string) (*Card, error) {
	if !boardcontract.IsBeadID(item) {
		if b.Required {
			return nil, fmt.Errorf("invalid bead id %q", item)
		}
		return nil, nil
	}
	raw, err := b.Run([]string{"bd", "--readonly", "--sandbox", "where", "--json"})
	if err != nil {
		var answer struct{ Error string }
		if !b.Required && json.Unmarshal(raw, &answer) == nil && answer.Error == "no_beads_directory" {
			return nil, nil
		}
		return nil, err
	}
	rows, err := b.cards("bd", "--readonly", "--sandbox", "list", "--all", "--id", item, "--limit", "0", "--json")
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 && !b.Required {
		return nil, nil
	}
	if len(rows) != 1 || rows[0].ID != item {
		return nil, fmt.Errorf("cannot resolve exact card %s", item)
	}
	return &rows[0], nil
}

// ReadyFleet returns the first three candidates in Beads priority order,
// which breaks ties by creation time and then issue ID.
func (b Beads) ReadyFleet() ([]Card, error) {
	rows, err := b.cards("bd", "--readonly", "--sandbox", "ready", "--unassigned", "--label", "fleet", "--sort", "priority", "--limit", "3", "--json")
	if err != nil {
		return nil, err
	}
	for _, c := range rows {
		if c.Assignee != "" {
			return nil, fmt.Errorf("Beads returned assigned card %s as ready for a fleet claim", c.ID)
		}
	}
	return rows, nil
}

// ActiveFor returns the seat's counted active work under the shared
// boardcontract active-work rule, regardless of labels. Epics, blocked tasks,
// and human-owned work (user or human label) are excluded.
func (b Beads) ActiveFor(seat string) ([]Card, error) {
	if err := fsq.ValidateHandle(seat); err != nil {
		return nil, err
	}
	rows, err := b.cards("bd", "--readonly", "--sandbox", "list", "--status", "in_progress", "--assignee", seat, "--limit", "0", "--json")
	if err != nil {
		return nil, err
	}
	for _, c := range rows {
		if !boardcontract.DispatchCardHeld(c.Status, c.Assignee, seat) {
			return nil, fmt.Errorf("Beads returned card %s outside the active work for %s", c.ID, seat)
		}
	}
	blockerIDs := collectBlockerIDs(rows)
	var openBlockers map[string]bool
	if len(blockerIDs) > 0 {
		openBlockers, err = b.openBlockers(blockerIDs)
		if err != nil {
			return nil, err
		}
	}
	items := make([]boardcontract.ActiveWorkItem, 0, len(rows))
	for _, c := range rows {
		items = append(items, cardActiveWorkItem(c, openBlockers))
	}
	summary := boardcontract.CountActiveWork(items)
	if summary.Active == 0 {
		return []Card{}, nil
	}
	counted := make(map[string]bool, len(summary.ActiveIDs))
	for _, id := range summary.ActiveIDs {
		counted[id] = true
	}
	active := make([]Card, 0, summary.Active)
	for _, c := range rows {
		if counted[c.ID] {
			active = append(active, c)
		}
	}
	return active, nil
}

func collectBlockerIDs(rows []Card) []string {
	seen := map[string]bool{}
	var ids []string
	for _, c := range rows {
		if len(c.BlockedBy) > 0 || !boardcontract.ClassifyActiveWork(cardActiveWorkItem(c, nil)).Counted() {
			continue
		}
		for _, dep := range c.Dependencies {
			if dep.Type != "blocks" || dep.DependsOnID == "" || dep.DependsOnID == c.ID || !boardcontract.IsBeadID(dep.DependsOnID) {
				continue
			}
			if !seen[dep.DependsOnID] {
				seen[dep.DependsOnID] = true
				ids = append(ids, dep.DependsOnID)
			}
		}
	}
	slices.Sort(ids)
	return ids
}

func (b Beads) openBlockers(ids []string) (map[string]bool, error) {
	rows, err := b.cards("bd", "--readonly", "--sandbox", "list", "--all", "--id", strings.Join(ids, ","), "--limit", "0", "--json")
	if err != nil {
		return nil, err
	}
	open := make(map[string]bool, len(rows))
	for _, c := range rows {
		if c.Status != "closed" {
			open[c.ID] = true
		}
	}
	return open, nil
}

func cardActiveWorkItem(c Card, openBlockers map[string]bool) boardcontract.ActiveWorkItem {
	blocked := len(c.BlockedBy) > 0
	if !blocked && len(openBlockers) > 0 {
		for _, dep := range c.Dependencies {
			if dep.Type == "blocks" && dep.DependsOnID != "" && dep.DependsOnID != c.ID && openBlockers[dep.DependsOnID] {
				blocked = true
				break
			}
		}
	}
	return boardcontract.ActiveWorkItem{
		ID:        c.ID,
		Status:    c.Status,
		IssueType: c.IssueType,
		Assignee:  c.Assignee,
		Labels:    c.Labels,
		Blocked:   blocked,
	}
}

func (b Beads) cards(argv ...string) ([]Card, error) {
	raw, err := b.Run(argv)
	if err != nil {
		return nil, err
	}
	var rows []Card
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	if rows == nil {
		return nil, fmt.Errorf("unreadable Beads card response")
	}
	for _, c := range rows {
		if !boardcontract.IsBeadID(c.ID) || c.Status == "" {
			return nil, fmt.Errorf("invalid card in Beads response: %q", c.ID)
		}
	}
	return rows, nil
}

// Claim returns false without an error only when Beads reports that the
// candidate was claimed or became ineligible. Other failures may be partial.
func (b Beads) Claim(item, seat string) (bool, error) {
	if !boardcontract.IsBeadID(item) {
		return false, fmt.Errorf("invalid bead id %q", item)
	}
	if err := fsq.ValidateHandle(seat); err != nil {
		return false, err
	}
	rows, err := b.cards("bd", "update", item, "--actor", seat, "--claim", "--json")
	if err != nil {
		if claimLost(item, err) {
			return false, nil
		}
		return false, err
	}
	if len(rows) != 1 || rows[0].ID != item || rows[0].Assignee != seat || rows[0].Status != "in_progress" {
		return false, fmt.Errorf("Beads did not confirm claim of %s by %s", item, seat)
	}
	return true, nil
}

func claimLost(item string, err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	// With --json, bd update ends stderr with a per-ID failure report.
	// Both a refused claim and a storage failure otherwise exit 1.
	stderr := bytes.TrimSpace(exit.Stderr)
	line := stderr[bytes.LastIndexByte(stderr, '\n')+1:]
	var report struct {
		Failed []struct{ ID, Error string }
	}
	if json.Unmarshal(line, &report) != nil || len(report.Failed) != 1 || report.Failed[0].ID != item {
		return false
	}
	reason := report.Failed[0].Error
	// Embedded and proxied Beads use different operation prefixes.
	reason = strings.TrimPrefix(strings.TrimPrefix(reason, "updating issue: "), "claiming issue: ")
	return strings.HasPrefix(reason, "issue already claimed by ") ||
		strings.HasPrefix(reason, "issue already claimed: already assigned to ") ||
		strings.HasPrefix(reason, "issue not claimable: status ")
}

// Assign updates only the card generation dispatch read. Another queue may
// hold its own item lock, so the tracker precondition is the shared commit.
func (b Beads) Assign(item, status, assignee, seat string) error {
	return b.updateGeneration(item, status, assignee, seat)
}

// Move transfers only the holder generation dispatch read. The caller
// authorizes the move while holding its queue-local item lock.
func (b Beads) Move(item, status, assignee, seat string) error {
	return b.updateGeneration(item, status, assignee, seat)
}

func (b Beads) updateGeneration(item, status, assignee, seat string) error {
	argv := []string{"bd", "update", item, "--assignee", seat, "--status", "in_progress", "--if-status", status, "--if-assignee", assignee}
	_, err := b.Run(argv)
	return trackerPreconditionError(item, err)
}

func trackerPreconditionError(item string, err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 13 {
		return exitcode.ActionRequiredError("card %s changed after dispatch read it; another queue assigned it first", item)
	}
	return err
}
func (b Beads) Close(item, reason string) error {
	_, err := b.Run([]string{"bd", "close", item, "--force", "--reason", reason})
	return err
}
