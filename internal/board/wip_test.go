package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/wip"
)

func TestBoardWIPObservePersistAndFloorRender(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store := Store{Dir: dir}
	cfg := DefaultConfig()
	t0 := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	makeSnap := func(now time.Time, reviewWaitAge time.Duration, staleCount int) Snapshot {
		s := Snapshot{
			Generation:  1,
			PublishedAt: now,
			Tasks:       map[string]Task{},
			Facts:       map[string]AliasFact{},
			Messages:    map[string]Message{},
			Input:       Input{Known: map[string]string{}},
		}
		addBead := func(id, title, status string, state State, owner Owner, updatedAt time.Time) {
			ref, _ := Bead(id)
			alias := "beads:/work/.beads:" + id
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
				Evidence:   []Evidence{{Field: "status", Value: status, At: updatedAt}},
			}
			s.Tasks["bead:"+id] = Task{ID: "bead:" + id, Title: title, Authority: alias, Aliases: []string{alias}, Fact: fact, ObservedAt: now}
			s.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
			s.Input.Known[id] = status
		}

		// 1 active card on claude.
		addBead("act-1", "Active build", "in_progress", StateActive,
			Owner{Kind: OwnerAgent, Session: "s1", Handle: "claude"}, now.Add(-5*time.Minute))

		// Optional stale cards on codex (past StaleAfter).
		for i := range staleCount {
			addBead("stale-"+string(rune('a'+i)), "Stale work", "in_progress", StateActive,
				Owner{Kind: OwnerAgent, Session: "s1", Handle: "codex"}, now.Add(-48*time.Hour))
		}

		// 2 waiting PRs in review (standing queue: S(10m) = 2/3 > 0.5 -> KM median = reviewWaitAge).
		prRef1, _ := GitHubRepoRef("acme/app", 201)
		addBead("wait-1", "PR waiting review 1", "in_progress", StateActive,
			Owner{Kind: OwnerAgent, Session: "s1", Handle: "claude"}, now.Add(-reviewWaitAge))
		tw1 := s.Tasks["bead:wait-1"]
		tw1.Fact.Relations = []Relation{{Kind: RelationSameWork, To: prRef1, Basis: "external_ref"}}
		s.Tasks["bead:wait-1"] = tw1
		s.Facts[tw1.Authority] = AliasFact{Alias: tw1.Authority, Fact: tw1.Fact, ObservedAt: now}

		prRef2, _ := GitHubRepoRef("acme/app", 202)
		addBead("wait-2", "PR waiting review 2", "in_progress", StateActive,
			Owner{Kind: OwnerAgent, Session: "s1", Handle: "claude"}, now.Add(-reviewWaitAge))
		tw2 := s.Tasks["bead:wait-2"]
		tw2.Fact.Relations = []Relation{{Kind: RelationSameWork, To: prRef2, Basis: "external_ref"}}
		s.Tasks["bead:wait-2"] = tw2
		s.Facts[tw2.Authority] = AliasFact{Alias: tw2.Authority, Fact: tw2.Fact, ObservedAt: now}

		prOpen1 := Item{
			Ref: prRef1, Title: "PR #201", State: StateActive, Structural: true,
			Owner:     Owner{Kind: OwnerAgent, Session: "s1", Handle: "claude"},
			UpdatedAt: now.Add(-reviewWaitAge),
			Reason:    Reason{Field: "updatedAt", Since: now.Add(-reviewWaitAge)},
			Evidence: []Evidence{
				{Field: "type", Value: ForgePullRequest, At: now.Add(-reviewWaitAge)},
				{Field: "createdAt", At: now.Add(-reviewWaitAge)},
			},
		}
		prOpen2 := Item{
			Ref: prRef2, Title: "PR #202", State: StateActive, Structural: true,
			Owner:     Owner{Kind: OwnerAgent, Session: "s1", Handle: "claude"},
			UpdatedAt: now.Add(-reviewWaitAge),
			Reason:    Reason{Field: "updatedAt", Since: now.Add(-reviewWaitAge)},
			Evidence: []Evidence{
				{Field: "type", Value: ForgePullRequest, At: now.Add(-reviewWaitAge)},
				{Field: "createdAt", At: now.Add(-reviewWaitAge)},
			},
		}

		// Seed a historical merged PR so review_wait establishes a 10m baseline.
		histPRRef, _ := GitHubRepoRef("acme/app", 200)
		addBead("hist-1", "Merged PR", "closed", StateDone,
			Owner{Kind: OwnerAgent, Session: "s1", Handle: "claude"}, now.Add(-1*time.Hour))
		th := s.Tasks["bead:hist-1"]
		th.Fact.Relations = []Relation{{Kind: RelationSameWork, To: histPRRef, Basis: "external_ref"}}
		s.Tasks["bead:hist-1"] = th
		s.Facts[th.Authority] = AliasFact{Alias: th.Authority, Fact: th.Fact, ObservedAt: now}
		prMerged := Item{
			Ref: histPRRef, Title: "PR #200", State: StateDone, Structural: true,
			Owner:     Owner{Kind: OwnerAgent, Session: "s1", Handle: "claude"},
			UpdatedAt: now.Add(-60 * time.Minute),
			Reason:    Reason{Field: "mergedAt", Since: now.Add(-60 * time.Minute)},
			Evidence: []Evidence{
				{Field: "type", Value: ForgePullRequest, At: now.Add(-60 * time.Minute)},
				{Field: "createdAt", At: now.Add(-70 * time.Minute)},
				{Field: "default_base_merge", Value: "true", At: now.Add(-60 * time.Minute)},
			},
		}

		s.Input.Results = []NamedResult{
			{Name: "amq", Result: Result{
				Status:     StatusOK,
				ObservedAt: now,
				AMQ:        &AMQContext{Project: "demo", Sessions: []SessionInfo{{Name: "s1", Agents: []string{"claude", "codex"}}}},
				Roster: []RosterEntry{
					{Session: "s1", Handle: "claude", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastSentAt: now.Add(-time.Minute)},
					{Session: "s1", Handle: "codex", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastSentAt: now.Add(-time.Minute)},
				},
			}},
			{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{prOpen1, prOpen2, prMerged}}},
		}
		return s
	}

	// Pass 1: establishes baseline (10m) and arms CoDel persistence on 50m review wait.
	snap1 := makeSnap(t0, 50*time.Minute, 1)
	dec1, err := store.StepAndSaveWIP(snap1, cfg, wip.ProfileAggressive, t0)
	if err != nil {
		t.Fatalf("StepAndSaveWIP pass 1: %v", err)
	}
	if dec1.Board.Active != 3 { // 1 active + 2 waiting
		t.Fatalf("pass 1 Board.Active = %d, want 3", dec1.Board.Active)
	}
	// Verify PR 2 signals ONLY: quota, rework, external must all be inactive/neutral.
	for _, sig := range dec1.Board.Signals {
		if sig.Signal == wip.SignalExternal && sig.Active {
			t.Fatalf("external board signal must stay inactive in PR 2: %+v", sig)
		}
	}
	for _, sig := range dec1.Seats["codex"].Signals {
		if (sig.Signal == wip.SignalQuota || sig.Signal == wip.SignalRework || sig.Signal == wip.SignalExternal) && sig.Active {
			t.Fatalf("PR 3 seat signal %s must stay inactive in PR 2: %+v", sig.Signal, sig)
		}
	}
	// Stale work signal on codex must activate.
	if dec1.Seats["codex"].Bottleneck.Signal != wip.SignalStaleWork {
		t.Fatalf("codex bottleneck = %+v, want stale_work", dec1.Seats["codex"].Bottleneck)
	}

	// Verify wip-state.json exists atomically and is compact.
	info, err := os.Stat(filepath.Join(dir, wipStateFile))
	if err != nil {
		t.Fatalf("wip-state.json missing: %v", err)
	}
	if info.Size() == 0 || info.Size() > 32*1024 {
		t.Fatalf("unexpected wip-state.json size %d", info.Size())
	}

	// Pass 2 (+12m >= 10m baseline): standing review wait triggers board congestion!
	t1 := t0.Add(12 * time.Minute)
	snap2 := makeSnap(t1, 62*time.Minute, 1)
	dec2, err := store.StepAndSaveWIP(snap2, cfg, wip.ProfileAggressive, t1)
	if err != nil {
		t.Fatalf("StepAndSaveWIP pass 2: %v", err)
	}
	if dec2.Board.Bottleneck.Signal != wip.SignalReviewWait || dec2.Board.X <= 0 {
		t.Fatalf("expected persistent review_wait congestion on pass 2, got bottleneck=%+v X=%.2f", dec2.Board.Bottleneck, dec2.Board.X)
	}

	// Read back decision and project Floor text + JSON.
	loaded, ok := store.ReadWIPDecision()
	if !ok || loaded.Board.Bottleneck.Signal != wip.SignalReviewWait {
		t.Fatalf("ReadWIPDecision = %+v (ok=%v)", loaded, ok)
	}
	snap2.WIP = loaded
	model := snap2.Project(cfg, t1, "test")
	if model.WIP == nil || model.WIP.Board.Active != model.ActiveWork.TotalCounted {
		t.Fatalf("model.WIP=%+v disagrees with ActiveWork=%+v", model.WIP, model.ActiveWork)
	}

	var floorText strings.Builder
	if err := WriteViewText(&floorText, model, "floor"); err != nil {
		t.Fatalf("WriteViewText(floor): %v", err)
	}
	for _, want := range []string{"WIP 3 / target", "aggressive", "congested", "review_wait", "stale_work", "pressure="} {
		if !strings.Contains(floorText.String(), want) {
			t.Errorf("floor view missing %q:\n%s", want, floorText.String())
		}
	}

	rawModel, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawModel), `"wip":`) {
		t.Errorf("model JSON missing embedded wip decision")
	}
}

func TestBoardWIPPhase3QuotaReworkAndExternalSignals(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store := Store{Dir: dir}
	cfg := DefaultConfig()
	now := time.Date(2026, 12, 29, 19, 0, 30, 0, time.UTC)

	// 1. Account usage telemetry:
	// - codex: tight 5h window (85% used with 2h remaining -> elapsed=3h, d = 85/3 * 2 / 15 = 3.78 -> x_quota = 1.0)
	// - claude: healthy 7d window (10% used with 6d remaining -> elapsed=1d, d = 10 * 6 / 90 = 0.67 -> x_quota = -0.33)
	// - agy: exhausted reached limit -> QuotaExhausted = true
	// - stale-seat: stale limit (resets in the past) -> ignored (neutral)
	used85 := 85.0
	used10 := 10.0
	used99 := 99.0
	reset2h := now.Add(2 * time.Hour)
	reset6d := now.Add(6 * 24 * time.Hour)
	resetPast := now.Add(-10 * time.Minute)

	model := Model{
		GeneratedAt: now,
		Stations: []Station{
			{Session: "s1", Handle: "codex", Harness: "codex", State: StationWorking},
			{Session: "s1", Handle: "claude", Harness: "claude", State: StationWorking},
			{Session: "s1", Handle: "agy", Harness: "agy", State: StationWorking},
			{Session: "s1", Handle: "stale-seat", Harness: "pi", State: StationWorking},
		},
		Usage: &UsageView{
			Accounts: []AccountUsage{
				{
					Key:     "codex-sub",
					Harness: "codex",
					Active:  true,
					Workers: []WorkerUsage{{Session: "s1", Handle: "codex"}},
					Limits: []usage.Limit{
						{Kind: "window", Name: "5h", WindowMinutes: 300, UsedPercent: &used85, ResetsAt: &reset2h, AsOf: now.Add(-time.Minute)},
						{Kind: "window", Name: "7d", WindowMinutes: 7 * 24 * 60, UsedPercent: &used10, ResetsAt: &reset6d, AsOf: now.Add(-time.Minute)},
					},
				},
				{
					Key:     "claude-sub",
					Harness: "claude",
					Active:  true,
					Workers: []WorkerUsage{{Session: "s1", Handle: "claude"}},
					Limits: []usage.Limit{
						{Kind: "window", Name: "7d", WindowMinutes: 7 * 24 * 60, UsedPercent: &used10, ResetsAt: &reset6d, AsOf: now.Add(-time.Minute)},
					},
				},
				{
					Key:     "agy-sub",
					Harness: "agy",
					Active:  true,
					Limits: []usage.Limit{
						{Kind: "reached", Name: "5h", ResetsAt: &reset2h, AsOf: now.Add(-time.Minute)},
					},
				},
				{
					Key:     "pi-stale",
					Harness: "pi",
					Active:  true,
					Workers: []WorkerUsage{{Session: "s1", Handle: "stale-seat"}},
					Limits: []usage.Limit{
						{Kind: "window", Name: "5h", WindowMinutes: 300, UsedPercent: &used99, ResetsAt: &resetPast, AsOf: now.Add(-time.Hour)},
					},
				},
			},
		},
	}

	quotas := extractSeatQuotas(model, now)
	if quotas["codex"] == nil || quotas["codex"].WindowName != "5h" {
		t.Fatalf("expected tightest codex quota from 5h window, got %+v", quotas["codex"])
	}
	if quotas["claude"] == nil || quotas["claude"].WindowName != "7d" {
		t.Fatalf("expected claude quota from 7d window, got %+v", quotas["claude"])
	}
	if quotas["agy"] == nil || quotas["agy"].Used != 100 {
		t.Fatalf("expected single-account harness fallback exhausted quota for agy, got %+v", quotas["agy"])
	}
	if quotas["stale-seat"] != nil {
		t.Fatalf("expired quota limit must be ignored, got %+v", quotas["stale-seat"])
	}

	// 2. Closed obligation rework history: 5 tasks for codex (4 bounced), 5 for claude (1 bounced).
	snap := Snapshot{
		Generation:  1,
		PublishedAt: now,
		Tasks:       map[string]Task{},
		Facts:       map[string]AliasFact{},
		Messages:    map[string]Message{},
		Input: Input{
			Known: map[string]string{},
			Results: []NamedResult{
				{Name: "amq", Result: Result{
					Status:     StatusOK,
					ObservedAt: now,
					AMQ:        &AMQContext{Project: "demo", Sessions: []SessionInfo{{Name: "s1", Agents: []string{"codex", "claude"}}}},
					Roster: []RosterEntry{
						{Session: "s1", Handle: "codex", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastSentAt: now.Add(-time.Minute)},
						{Session: "s1", Handle: "claude", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastSentAt: now.Add(-time.Minute)},
					},
				}},
			},
		},
	}
	addClosedObligation := func(id, owner string, bounced bool, at time.Time) {
		openID := "open-" + id
		closeID := "close-" + id
		snap.Messages[openID] = Message{
			Session: "s1", ID: openID, Thread: "work/" + id, Kind: format.KindTodo,
			From: "lead", To: []string{owner}, Subject: id, Created: at.Add(-20 * time.Minute).UTC().Format(time.RFC3339),
		}
		if bounced {
			revID := "rev-" + id
			snap.Messages[revID] = Message{
				Session: "s1", ID: revID, Thread: "work/" + id, Kind: format.KindStatus,
				From: "lead", To: []string{owner}, Refs: []string{openID}, Created: at.Add(-10 * time.Minute).UTC().Format(time.RFC3339),
			}
		} else {
			// A follow-up nudge must NOT count as a rework bounce.
			fuID := "fu-" + id
			snap.Messages[fuID] = Message{
				Session: "s1", ID: fuID, Thread: "work/" + id, Kind: format.KindStatus,
				From: "lead", To: []string{owner}, Refs: []string{openID}, Labels: []string{"follow-up"}, Created: at.Add(-10 * time.Minute).UTC().Format(time.RFC3339),
			}
		}
		snap.Messages[closeID] = Message{
			Session: "s1", ID: closeID, Thread: "work/" + id, Kind: format.KindStatus,
			From: "lead", To: []string{owner}, Refs: []string{openID}, Labels: []string{"closed"}, Created: at.UTC().Format(time.RFC3339),
		}
	}
	for i := range 5 {
		addClosedObligation("cx-"+string(rune('a'+i)), "codex", i < 4, now.Add(-time.Duration(50-i*5)*time.Minute))
		addClosedObligation("cl-"+string(rune('a'+i)), "claude", i == 0, now.Add(-time.Duration(48-i*5)*time.Minute))
	}

	reworkEvents := extractReworkEvents(snap)
	if len(reworkEvents) != 10 {
		t.Fatalf("extractReworkEvents len = %d, want 10", len(reworkEvents))
	}

	// 3. External pressure JSON contract (valid vs strict fail-open on corrupt/expired).
	extPath := filepath.Join(dir, wipPressureFile)
	if err := os.WriteFile(extPath, []byte(`{not-valid-json`), 0o600); err != nil {
		t.Fatal(err)
	}
	if ext := ReadExternalPressure(extPath, now); ext != nil {
		t.Fatalf("corrupt wip-pressure.json must fail open, got %+v", ext)
	}
	if err := os.WriteFile(extPath, []byte(`{"version":1,"updated_at":"2026-12-29T18:50:00Z","ttl_s":60,"signals":[{"name":"compute_queue","pressure":0.95}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if ext := ReadExternalPressure(extPath, now); ext != nil {
		t.Fatalf("expired wip-pressure.json must fail open, got %+v", ext)
	}

	// Write valid fresh wip-pressure.json and run StepAndSaveWIPWithOptions end-to-end.
	if err := os.WriteFile(extPath, []byte(`{
		"version": 1,
		"updated_at": "2026-12-29T19:00:00Z",
		"ttl_s": 60,
		"signals": [
			{"name": "compute_queue", "pressure": 0.90, "detail": "queue=4 ratio=2.10"}
		]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dec, err := store.StepAndSaveWIPWithOptions(snap, cfg, WIPStepOptions{Profile: wip.ProfileAggressive}, now)
	if err != nil {
		t.Fatalf("StepAndSaveWIPWithOptions: %v", err)
	}
	if dec.Board.Bottleneck.Signal != wip.SignalExternal || dec.Board.Bottleneck.SubSignal != "compute_queue" || dec.Board.X <= 0 {
		t.Fatalf("expected board external:compute_queue bottleneck, got %+v X=%.2f", dec.Board.Bottleneck, dec.Board.X)
	}
	if dec.Seats["codex"].Bottleneck.Signal != wip.SignalRework || dec.Seats["codex"].X <= 0 {
		t.Fatalf("expected codex rework bottleneck, got %+v X=%.2f", dec.Seats["codex"].Bottleneck, dec.Seats["codex"].X)
	}
	if dec.Seats["claude"].X > 0 {
		t.Fatalf("claude with 1/5 bounces should remain neutral, got %+v", dec.Seats["claude"])
	}

	line := wip.FormatBoardLine(dec)
	for _, want := range []string{"external:compute_queue", "queue=4 ratio=2.10", "codex rework:"} {
		if !strings.Contains(line, want) {
			t.Errorf("board line missing %q:\n%s", want, line)
		}
	}
}
