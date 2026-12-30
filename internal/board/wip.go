package board

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// wipFacts projects the facts behind the dispatch limits. It refuses when a
// source of these facts was not read in this pass: an old read would count
// merged pull requests as waiting ones.
func wipFacts(s Snapshot, cfg Config, now time.Time) (boardcontract.WIPFacts, error) {
	m := s.ProjectCheck(cfg, now, Freshness{})
	facts := boardcontract.WIPFacts{
		Schema: boardcontract.WIPFactsSchema, ObservedAt: now,
		Seats: []boardcontract.WIPSeat{}, Reviews: []boardcontract.WIPReview{}, Stale: []string{},
	}
	for _, src := range m.Sources {
		if src.Name != "amq" && src.Name != "beads" && src.Name != "github" {
			continue
		}
		if src.ReadFailed {
			return facts, fmt.Errorf("source %s did not read", src.Name)
		}
		if src.Status != StatusDisabled && !src.ObservedAt.IsZero() && src.ObservedAt.Before(facts.ObservedAt) {
			facts.ObservedAt = src.ObservedAt
		}
	}
	for _, session := range m.Roster {
		for _, agent := range slices.Concat(session.Agents, session.Quiet) {
			if !agent.Human {
				facts.Seats = append(facts.Seats, boardcontract.WIPSeat{Session: agent.Session, Handle: agent.Handle})
			}
		}
	}
	for _, st := range m.Stations {
		if st.builder() && (st.Wake.Live || st.State == StationWorking) {
			facts.LiveBuilders++
		}
	}
	for _, card := range m.FlowCards() {
		if card.current {
			addWIPCard(&facts, card, cfg, now)
		}
	}
	// One pull request counts once, under its task when a card names one.
	slices.SortFunc(facts.Reviews, func(a, b boardcontract.WIPReview) int {
		return cmp.Or(strings.Compare(a.PR, b.PR), strings.Compare(b.Task, a.Task))
	})
	facts.Reviews = slices.CompactFunc(facts.Reviews, func(a, b boardcontract.WIPReview) bool { return a.PR == b.PR })
	slices.Sort(facts.Stale)
	facts.Merged = mergedInWIPWindow(s.Input.Results, cfg)
	return facts, nil
}

// addWIPCard records the card's open pull requests. A task in review is never
// stale: it waits for its reviewer, not for its author.
func addWIPCard(facts *boardcontract.WIPFacts, card Card, cfg Config, now time.Time) {
	task, active, inReview := "", false, false
	var newest time.Time
	for _, it := range card.Items {
		if it.Ref.Kind == RefBead && it.State != StateDone && task == "" {
			task = it.Ref.ID
			active, _ = trackerItemCounts(it, it.Owner.Handle)
		}
		if it.UpdatedAt.After(newest) {
			newest = it.UpdatedAt
		}
	}
	for _, it := range card.Items {
		if ForgeType(it) == ForgePullRequest && it.State != StateDone && !isDraft(it) {
			inReview = true
			facts.Reviews = append(facts.Reviews, boardcontract.WIPReview{PR: it.Ref.ID, Task: task})
		}
	}
	if !inReview && active && !newest.IsZero() && now.Sub(newest) > cfg.StaleAfter {
		facts.Stale = append(facts.Stale, task)
	}
}

// mergedInWIPWindow counts the distinct pull requests merged in the window
// before the GitHub read. It is nil when that read did not cover the window.
func mergedInWIPWindow(results []NamedResult, cfg Config) *int {
	for _, nr := range results {
		r := nr.Result
		if nr.Name != "github" || r.Status != StatusOK {
			continue
		}
		if cfg.ShippedWindow < boardcontract.WIPMergeWindow || r.Coverage.Window != "" || r.Coverage.Skipped > 0 {
			return nil
		}
		since := r.ObservedAt.Add(-boardcontract.WIPMergeWindow)
		merged := map[Ref]bool{}
		for _, it := range r.Items {
			if ForgeType(it) == ForgePullRequest && it.State == StateDone && !it.Reason.Since.Before(since) {
				merged[it.Ref] = true
			}
		}
		count := len(merged)
		return &count
	}
	return nil
}

// PublishWIPFacts replaces the board's dispatch facts. A pass that finishes
// late does not replace the facts of a later read.
func (s Store) PublishWIPFacts(state Snapshot, cfg Config, now time.Time) error {
	facts, err := wipFacts(state, cfg, now)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(facts)
	if err != nil {
		return err
	}
	name := filepath.Base(boardcontract.WIPFactsPath)
	path := filepath.Join(s.Dir, name)
	return lock.WithExclusiveFileLock(path+".lock", func() error {
		var held boardcontract.WIPFacts
		if old, err := os.ReadFile(path); err == nil && json.Unmarshal(old, &held) == nil &&
			held.CheckFresh(now) == nil && held.ObservedAt.After(facts.ObservedAt) {
			return nil
		}
		_, err := fsq.WriteFileAtomicFollowLinks(s.Dir, name, raw, 0o600)
		return err
	})
}
