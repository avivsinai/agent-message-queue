package board

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
)

func TestBoardActiveWorkClassificationAndNotCountedBreakdown(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	s := Snapshot{
		Generation:  1,
		PublishedAt: now,
		Tasks:       map[string]Task{},
		Facts:       map[string]AliasFact{},
		Messages:    map[string]Message{},
		Input: Input{
			Known: map[string]string{},
		},
	}

	addBead := func(id, title, status, issueType string, state State, owner Owner, updatedAt time.Time, extra ...Evidence) {
		ref, _ := Bead(id)
		alias := "beads:/work/.beads:" + id
		ev := append([]Evidence{{Field: "status", Value: status, At: updatedAt}}, extra...)
		if issueType != "" {
			ev = append(ev, Evidence{Field: "issue_type", Value: issueType, At: updatedAt})
		}
		fact := Item{
			Source:     "beads",
			Namespace:  "/work/.beads",
			Ref:        ref,
			Title:      title,
			State:      state,
			Owner:      owner,
			Structural: true,
			UpdatedAt:  updatedAt,
			Reason:     Reason{Field: "status", Text: status, Since: updatedAt},
			Evidence:   ev,
		}
		s.Tasks["bead:"+id] = Task{ID: "bead:" + id, Title: title, Authority: alias, Aliases: []string{alias}, Fact: fact, ObservedAt: now}
		s.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
		s.Input.Known[id] = status
	}

	// Counted active work on a live seat.
	addBead("demo-active", "Active implementation", "in_progress", "task", StateActive,
		Owner{Kind: OwnerAgent, Session: "s1", Handle: "live"}, now.Add(-15*time.Minute))

	// Counted waiting work (in review PR) even though its builder seat is Off.
	prOpenRef, _ := GitHubRepoRef("acme/app", 101)
	addBead("demo-waiting", "PR in review", "in_progress", "task", StateActive,
		Owner{Kind: OwnerAgent, Session: "s1", Handle: "dark"}, now.Add(-20*time.Minute))
	tWait := s.Tasks["bead:demo-waiting"]
	tWait.Fact.Relations = []Relation{{Kind: RelationSameWork, To: prOpenRef, Basis: "external_ref"}}
	s.Tasks["bead:demo-waiting"] = tWait
	s.Facts[tWait.Authority] = AliasFact{Alias: tWait.Authority, Fact: tWait.Fact, ObservedAt: now}

	// Uncounted: epic with a child (omitted from Flow, still in Columns).
	addBead("demo-epic", "Big epic", "in_progress", "epic", StateActive,
		Owner{Kind: OwnerAgent, Session: "s1", Handle: "live"}, now.Add(-30*time.Minute))
	epicRef, _ := Bead("demo-epic")
	addBead("demo-epic-child", "Open child", "open", "task", StateOpenUnowned,
		Owner{Kind: OwnerNone}, now.Add(-25*time.Minute))
	tChild := s.Tasks["bead:demo-epic-child"]
	tChild.Fact.Relations = []Relation{{Kind: RelationRelated, To: epicRef, Basis: "parent-child"}}
	s.Tasks["bead:demo-epic-child"] = tChild
	s.Facts[tChild.Authority] = AliasFact{Alias: tChild.Authority, Fact: tChild.Fact, ObservedAt: now}

	// Uncounted: blocked in-progress card.
	addBead("demo-blocked", "Waiting on dep", "in_progress", "task", StateBlocked,
		Owner{Kind: OwnerAgent, Session: "s1", Handle: "live"}, now.Add(-10*time.Minute))

	// Uncounted: owner (user assignee + native human label).
	addBead("demo-owner-user", "Owner work", "in_progress", "task", StateActive,
		Owner{Kind: OwnerHuman, Display: "user"}, now.Add(-10*time.Minute))
	addBead("demo-owner-label", "Human labeled", "in_progress", "task", StateNeedsHuman,
		Owner{Kind: OwnerHuman, Display: "you"}, now.Add(-10*time.Minute))
	tHuman := s.Tasks["bead:demo-owner-label"]
	tHuman.Fact.BeadCards = &BeadCards{Human: true}
	s.Tasks["bead:demo-owner-label"] = tHuman
	s.Facts[tHuman.Authority] = AliasFact{Alias: tHuman.Authority, Fact: tHuman.Fact, ObservedAt: now}

	// Uncounted: merged PR with open bead.
	prMergedRef, _ := GitHubRepoRef("acme/app", 102)
	addBead("demo-merged", "Merged PR open bead", "in_progress", "task", StateActive,
		Owner{Kind: OwnerAgent, Session: "s1", Handle: "live"}, now.Add(-2*time.Hour))
	tMerged := s.Tasks["bead:demo-merged"]
	tMerged.Fact.Relations = []Relation{{Kind: RelationSameWork, To: prMergedRef, Basis: "external_ref"}}
	s.Tasks["bead:demo-merged"] = tMerged
	s.Facts[tMerged.Authority] = AliasFact{Alias: tMerged.Authority, Fact: tMerged.Fact, ObservedAt: now}

	// Uncounted: paused/dark seat (old enough to be stale, but paused beats stale).
	addBead("demo-paused", "Dark seat task", "in_progress", "task", StateActive,
		Owner{Kind: OwnerAgent, Session: "s1", Handle: "dark"}, now.Add(-72*time.Hour))

	// Uncounted: stale (one past StaleAfter, one with expired lease) on live seat.
	addBead("demo-stale-age", "Aged task", "in_progress", "task", StateActive,
		Owner{Kind: OwnerAgent, Session: "s1", Handle: "live"}, now.Add(-48*time.Hour))
	addBead("demo-stale-lease", "Expired lease task", "in_progress", "task", StateActive,
		Owner{Kind: OwnerAgent, Session: "s1", Handle: "live"}, now.Add(-10*time.Minute),
		Evidence{Field: FieldLeaseExpiresAt, Value: now.Add(-5 * time.Minute).Format(time.RFC3339), At: now.Add(-5 * time.Minute)})

	// Out of active-work scope: unstarted open blocked bead, open epic, closed bead.
	addBead("demo-open-blocked", "Unstarted blocked", "open", "task", StateBlocked,
		Owner{Kind: OwnerNone}, now.Add(-10*time.Minute))
	addBead("demo-open-epic", "Open epic", "open", "epic", StateOpenUnowned,
		Owner{Kind: OwnerNone}, now.Add(-10*time.Minute))
	addBead("demo-closed", "Shipped work", "closed", "task", StateDone,
		Owner{Kind: OwnerAgent, Session: "s1", Handle: "live"}, now.Add(-1*time.Hour),
		Evidence{Field: "closed_at", At: now.Add(-1 * time.Hour)})

	prOpen := Item{
		Ref: prOpenRef, Title: "PR #101", State: StateActive, Structural: true,
		Owner:     Owner{Kind: OwnerAgent, Session: "s1", Handle: "dark"},
		UpdatedAt: now.Add(-15 * time.Minute),
		Evidence:  []Evidence{{Field: "type", Value: ForgePullRequest, At: now.Add(-15 * time.Minute)}},
	}
	prMerged := Item{
		Ref: prMergedRef, Title: "PR #102", State: StateDone, Structural: true,
		Owner:     Owner{Kind: OwnerAgent, Session: "s1", Handle: "live"},
		UpdatedAt: now.Add(-30 * time.Minute),
		Reason:    Reason{Field: "mergedAt", Since: now.Add(-30 * time.Minute)},
		Evidence: []Evidence{
			{Field: "type", Value: ForgePullRequest, At: now.Add(-30 * time.Minute)},
			{Field: "default_base_merge", Value: "true", At: now.Add(-30 * time.Minute)},
		},
	}

	s.Input.Results = []NamedResult{
		{Name: "amq", Result: Result{
			Status:     StatusOK,
			ObservedAt: now,
			AMQ:        &AMQContext{Project: "demo", Sessions: []SessionInfo{{Name: "s1", Agents: []string{"live", "dark"}}}},
			Roster: []RosterEntry{
				{Session: "s1", Handle: "live", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastSentAt: now.Add(-2 * time.Minute)},
				{Session: "s1", Handle: "dark", ValidHandle: true, Counted: true, LastSentAt: now.Add(-4 * time.Hour)},
			},
		}},
		{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{prOpen, prMerged}}},
	}

	m := s.Project(cfg, now, "test")

	if m.ActiveWork.Active != 1 || m.ActiveWork.Waiting != 1 || m.ActiveWork.TotalCounted != 2 || m.ActiveWork.NotCountedTotal != 8 {
		t.Fatalf("ActiveWork = %+v, want active=1 waiting=1 total_counted=2 not_counted_total=8", m.ActiveWork)
	}
	if !slices.Equal(m.ActiveWork.ActiveIDs, []string{"bead:demo-active"}) {
		t.Errorf("ActiveIDs = %v, want [bead:demo-active]", m.ActiveWork.ActiveIDs)
	}
	if !slices.Equal(m.ActiveWork.WaitingIDs, []string{"bead:demo-waiting"}) {
		t.Errorf("WaitingIDs = %v, want [bead:demo-waiting]", m.ActiveWork.WaitingIDs)
	}

	wantUncounted := map[boardcontract.ActiveWorkReason][]string{
		boardcontract.ReasonEpic:       {"bead:demo-epic"},
		boardcontract.ReasonBlocked:    {"bead:demo-blocked"},
		boardcontract.ReasonOwner:      {"bead:demo-owner-label", "bead:demo-owner-user"},
		boardcontract.ReasonMergedOpen: {"bead:demo-merged"},
		boardcontract.ReasonPaused:     {"bead:demo-paused"},
		boardcontract.ReasonStale:      {"bead:demo-stale-age", "bead:demo-stale-lease"},
	}
	if len(m.ActiveWork.NotCounted) != len(boardcontract.ActiveWorkReasons) {
		t.Fatalf("NotCounted = %+v, want %d groups", m.ActiveWork.NotCounted, len(boardcontract.ActiveWorkReasons))
	}
	for i, reason := range boardcontract.ActiveWorkReasons {
		g := m.ActiveWork.NotCounted[i]
		if g.Reason != reason || !slices.Equal(g.IDs, wantUncounted[reason]) || g.Count != len(wantUncounted[reason]) {
			t.Errorf("NotCounted[%d] = %+v, want reason=%q ids=%v", i, g, reason, wantUncounted[reason])
		}
	}

	// Uncounted cards stay visible on Flow (never hidden).
	flowCards := map[string]Stage{}
	for _, stage := range m.Flow {
		for _, id := range stage.CardIDs {
			flowCards[id] = stage.ID
		}
	}
	for _, id := range []string{"bead:demo-active", "bead:demo-waiting", "bead:demo-blocked", "bead:demo-owner-user", "bead:demo-paused", "bead:demo-stale-age", "bead:demo-stale-lease", "bead:demo-merged"} {
		if _, ok := flowCards[id]; !ok {
			t.Errorf("card %s was hidden from Flow: %v", id, flowCards)
		}
	}

	// Overview text surfaces the not-counted breakdown under Flow.
	var overview strings.Builder
	if err := WriteText(&overview, m); err != nil {
		t.Fatal(err)
	}
	wantOverview := "not counted (8): 1 epic · 1 blocked · 2 owner · 1 merged PR, open bead · 1 paused/dark seat · 2 stale"
	if !strings.Contains(overview.String(), wantOverview) {
		t.Errorf("overview text missing %q:\n%s", wantOverview, overview.String())
	}

	// Flow text surfaces counted summary and Not counted breakdown with card IDs.
	var flowText strings.Builder
	if err := WriteViewText(&flowText, m, "flow"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"counted: 1 active · 1 waiting · " + wantOverview,
		"Not counted (8)",
		"epic (1): bead:demo-epic",
		"blocked (1): bead:demo-blocked",
		"owner (2): bead:demo-owner-label, bead:demo-owner-user",
		"merged PR, open bead (1): bead:demo-merged",
		"paused/dark seat (1): bead:demo-paused",
		"stale (2): bead:demo-stale-age, bead:demo-stale-lease",
	} {
		if !strings.Contains(flowText.String(), want) {
			t.Errorf("flow text missing %q:\n%s", want, flowText.String())
		}
	}

	// Flow view JSON and full Model JSON expose active_work.
	rawFlow, err := json.Marshal(flowViewFields(m))
	if err != nil {
		t.Fatal(err)
	}
	rawModel, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{"flow view": rawFlow, "model": rawModel} {
		var decoded struct {
			ActiveWork boardcontract.ActiveWorkSummary `json:"active_work"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal %s JSON: %v", name, err)
		}
		if decoded.ActiveWork.Active != 1 || decoded.ActiveWork.Waiting != 1 || decoded.ActiveWork.NotCountedTotal != 8 {
			t.Errorf("%s active_work = %+v", name, decoded.ActiveWork)
		}
	}

	// TrackerItemHeld agrees with the shared rule on tracker items.
	if !TrackerItemHeld(s.Tasks["bead:demo-active"].Fact, "live") {
		t.Error("TrackerItemHeld returned false for active card")
	}
	for _, id := range []string{"bead:demo-epic", "bead:demo-blocked", "bead:demo-owner-label"} {
		if TrackerItemHeld(s.Tasks[id].Fact, "live") {
			t.Errorf("TrackerItemHeld returned true for uncounted card %s", id)
		}
	}
}
