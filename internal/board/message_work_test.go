package board

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// Open agent requests are work on every board face, without duplicating a
// task or pull request that already owns the request.
func TestMessageWorkFlowAndFloor(t *testing.T) {
	t.Run("message only", func(t *testing.T) {
		now := requestNow
		todo := requestMessage("todo-work", format.KindTodo, "p2p/lead__builder", "lead", []string{"builder"}, "s1", now.Add(-2*time.Hour))
		todo.Subject = "Implement message work"
		review := requestMessage("review-work", format.KindReviewRequest, "p2p/lead__reviewer", "lead", []string{"reviewer"}, "s1", now.Add(-time.Hour))
		review.Subject = "Review message work"
		off := requestMessage("off-work", format.KindTodo, "p2p/lead__offseat", "lead", []string{"offseat"}, "s1", now.Add(-time.Hour))
		off.Subject = "Off seat work"
		// PR #3169 review: ordinary Off has no process_gone marker. Old
		// evidence and no live wake must not admit message-only work.
		stale := requestMessage("stale-work", format.KindTodo, "p2p/lead__stale", "lead", []string{"stale"}, "s1", now.Add(-time.Hour))
		stale.Subject = "Stale seat work"
		owner := requestMessage("owner-work", format.KindTodo, "p2p/builder__user", "builder", []string{"user"}, "s1", now.Add(-time.Hour))
		owner.Subject = "Owner decision"
		s := messageWorkSnapshot(now, todo, review, off, stale, owner)
		full, watch := messageWorkProjections(t, s, now)
		assertMessageWorkParity(t, full, watch)
		assertMessageWorkCounts(t, full, "Implement message work", "Review message work")
		assertMessageWorkSeats(t, full, "Implement message work", "Review message work")

		var text bytes.Buffer
		if err := WriteText(&text, full); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"in progress 1", "in review 1", "Implement message work", "Review message work"} {
			if !strings.Contains(text.String(), want) {
				t.Errorf("text does not contain %q:\n%s", want, text.String())
			}
		}
		// The flow text view prints when the todo was sent, as the page does.
		var flow bytes.Buffer
		if err := WriteViewText(&flow, full, "flow"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(flow.String(), "Implement message work · builder in s1 · asked 2 h\n") {
			t.Errorf("the flow text view does not print when the todo was sent:\n%s", flow.String())
		}
		encoded, err := json.Marshal(full)
		if err != nil {
			t.Fatal(err)
		}
		var decoded Model
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatal(err)
		}
		assertMessageWorkCounts(t, decoded, "Implement message work", "Review message work")
		assertMessageWorkSeats(t, decoded, "Implement message work", "Review message work")
		var page bytes.Buffer
		if err := WriteHTML(&page, full, ""); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"Implement message work", "Review message work", `<p class="work-age">asked 2 h ago</p>`, `<p class="work-age">asked 1 h ago</p>`} {
			if !strings.Contains(page.String(), want) {
				t.Errorf("HTML does not contain %q", want)
			}
		}
		homeCounts := map[string]int{}
		for _, stage := range readHomePage(full).Flow {
			homeCounts[stage.Title] = stage.Count
		}
		if homeCounts["In progress"] != 1 || homeCounts["In review"] != 1 {
			t.Errorf("HTML home Flow counts = %+v", homeCounts)
		}
		for _, unwanted := range []string{"Off seat work", "Stale seat work", "Owner decision ·"} {
			if strings.Contains(text.String(), unwanted) {
				t.Errorf("text shows excluded work %q", unwanted)
			}
		}
	})

	t.Run("existing cards own linked requests", func(t *testing.T) {
		now := requestNow
		todo := requestMessage("dispatch-work", format.KindTodo, format.DispatchThreadID("demo-task"), "lead", []string{"builder"}, "s1", now.Add(-2*time.Hour))
		todo.Subject = "Dispatch demo-task"
		todo.Context = map[string]any{format.TaskRefKey: "demo-task"}
		// A request with a reply deadline is also an ask of the model.
		todo.ReplyBy = now.Add(time.Hour).Format(time.RFC3339Nano)
		review := requestMessage("pr-work", format.KindReviewRequest, "p2p/lead__reviewer", "lead", []string{"reviewer"}, "s1", now.Add(-time.Hour))
		review.Subject = "Review https://github.com/example/repo/pull/12"
		s := messageWorkSnapshot(now, todo, review)
		beadRef, _ := Bead("demo-task")
		prRef, _ := ForgeItem("github.com", "example", "repo", 12)
		s.Input.Known = map[string]string{"demo-task": "in_progress"}
		s.Input.Results = append(s.Input.Results,
			NamedResult{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now, BeadIDs: s.Input.Known, Items: []Item{{
				Ref: beadRef, State: StateActive, Title: "Existing bead", Structural: true,
				Owner: Owner{Kind: OwnerAgent, Session: "s1", Handle: "builder"}, Reason: Reason{Since: now.Add(-3 * time.Hour)},
			}}}},
			NamedResult{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{{
				Ref: prRef, State: StateActive, Title: "Existing PR", Structural: true,
				Evidence: []Evidence{{Field: "type", Value: ForgePullRequest}, {Field: "isDraft", Value: "false"}},
				Reason:   Reason{Since: now.Add(-3 * time.Hour)},
			}}}},
		)
		full, watch := messageWorkProjections(t, s, now)
		assertMessageWorkParity(t, full, watch)
		assertMessageWorkCounts(t, full, "Existing bead", "Existing PR")
		for _, c := range full.FlowCards() {
			if c.Stage != "" && messageOnlyCard(c) {
				t.Errorf("linked request opened a second Flow card: %+v", c)
			}
		}
		// A review found the request to review a pull request that has a
		// card in "Work without a card". The floor names it as owner/repo#N.
		short := requestMessage("pr-short", format.KindReviewRequest, "p2p/lead__reviewer", "lead", []string{"reviewer"}, "s1", now.Add(-time.Hour))
		short.Subject = "Review example/repo#12 at 0123abc"
		named := messageWorkSnapshot(now, short)
		named.Input.Results = append(named.Input.Results, s.Input.Results[len(s.Input.Results)-1])
		// A review found that a model read back from JSON lists the requests
		// that cards own: its asks do not say which card owns them.
		encoded, err := json.Marshal(full)
		if err != nil {
			t.Fatal(err)
		}
		var decoded Model
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatal(err)
		}
		for _, row := range []struct {
			name  string
			model Model
		}{{"that names a pull request by its address", full}, {"that names a pull request as owner/repo#N", named.Project(DefaultConfig(), now, "test")}, {"of a model read back from JSON", decoded}} {
			var page bytes.Buffer
			if err := WriteHTML(&page, row.model, ""); err != nil {
				t.Fatal(err)
			}
			if html := withoutEmbeddedAssets(page.String()); strings.Contains(html, `id="work-nocard"`) {
				t.Errorf("a request %s, which a card owns, is work without a card: %s", row.name, sourceBlock(t, html, `id="work-nocard"`, `</section>`))
			}
		}
	})

	t.Run("one request naming two PRs keeps their cards and owners", func(t *testing.T) {
		now := requestNow
		review := requestMessage("two-pr-work", format.KindReviewRequest, "p2p/lead__reviewer", "lead", []string{"reviewer"}, "s1", now.Add(-time.Hour))
		review.Subject = "Review https://github.com/example/repo/pull/12 and https://github.com/example/repo/pull/13"
		s := messageWorkSnapshot(now, review)
		pr12, _ := ForgeItem("github.com", "example", "repo", 12)
		pr13, _ := ForgeItem("github.com", "example", "repo", 13)
		s.Input.Results = append(s.Input.Results, NamedResult{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{
			{Ref: pr12, State: StateActive, Title: "PR twelve", Structural: true, Owner: Owner{Kind: OwnerAgent, Session: "s1", Handle: "builder"}, Evidence: []Evidence{{Field: "type", Value: ForgePullRequest}, {Field: "isDraft", Value: "false"}}, Reason: Reason{Since: now.Add(-3 * time.Hour)}},
			{Ref: pr13, State: StateActive, Title: "PR thirteen", Structural: true, Owner: Owner{Kind: OwnerAgent, Session: "s1", Handle: "lead"}, Evidence: []Evidence{{Field: "type", Value: ForgePullRequest}, {Field: "isDraft", Value: "false"}}, Reason: Reason{Since: now.Add(-2 * time.Hour)}},
		}}})
		full, watch := messageWorkProjections(t, s, now)
		assertMessageWorkParity(t, full, watch)
		cards := full.FlowCards()
		var ids []string
		for _, stage := range full.Flow {
			if stage.ID == StageInReview {
				ids = stage.CardIDs
			}
		}
		if len(ids) != 2 {
			t.Fatalf("two PRs produced Flow %+v; columns=%+v", full.Flow, full.Columns)
		}
		expected := map[string]string{"PR twelve": "builder", "PR thirteen": "lead"}
		for _, id := range ids {
			c := cards[id]
			owner, ok := expected[c.Title]
			if !ok || len(c.Owners) != 1 || c.Owners[0].Handle != owner || len(c.Contested) != 0 {
				t.Errorf("PR card changed or contested: %+v", c)
			}
		}
		for _, c := range cards {
			if c.Stage != "" && messageOnlyCard(c) {
				t.Errorf("PR-linked request opened another Flow card: %+v", c)
			}
		}
	})
}

func messageWorkSnapshot(now time.Time, messages ...Message) Snapshot {
	s := requestSnapshot(messages...)
	s.Input.Now = now
	s.Input.Config = DefaultConfig()
	s.Input.Results[0].Result.ObservedAt = now
	s.Input.Results[0].Result.AMQ = &AMQContext{Project: "proj", Sessions: []SessionInfo{{Name: "s1", Path: "/base/s1"}}}
	for _, seat := range []string{"lead", "builder", "reviewer"} {
		s.Input.Results[0].Result.Roster = append(s.Input.Results[0].Result.Roster, RosterEntry{
			Session: "s1", Handle: seat, ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastReadAt: now, LastSentAt: now,
		})
	}
	s.Input.Results[0].Result.Roster = append(s.Input.Results[0].Result.Roster,
		RosterEntry{Session: "s1", Handle: "offseat", ValidHandle: true, Counted: true, Doorbell: &SeatDoorbell{ProcessGone: true}},
		RosterEntry{Session: "s1", Handle: "stale", ValidHandle: true, Counted: true, StartedAt: now.Add(-24 * time.Hour), LastReadAt: now.Add(-24 * time.Hour)},
	)
	for key, ob := range s.allObligations(s.Input.Config.obligationCutoff(now)) {
		if !ob.Open() || ob.Owner.Handle == reservedHuman || (ob.Opener.Kind != format.KindTodo && ob.Opener.Kind != format.KindReviewRequest) {
			continue
		}
		m := s.Messages[key]
		ref, ok := Obligation(ob.Key)
		if !ok {
			continue
		}
		created := ob.Opener.RawTime.UTC()
		it := Item{
			Ref: ref, State: StateActive, Title: m.Subject, Structural: true,
			Owner:      Owner{Kind: OwnerAgent, Session: ob.Owner.Session, Handle: ob.Owner.Handle},
			Requester:  &Owner{Kind: OwnerAgent, Session: ob.Requester.Session, Handle: ob.Requester.Handle},
			UpdatedAt:  created,
			Reason:     Reason{Field: "open obligation", Since: created},
			Evidence:   []Evidence{{Field: "kind", Value: m.Kind}, {Field: "status", Value: "pending"}},
			Obligation: &ObligationFacts{Thread: m.Thread, OpenerID: m.ID},
		}
		for _, forge := range ForgeURLRefs(m.Subject) {
			it.Relations = append(it.Relations, Relation{Kind: RelationRelated, To: forge, Basis: "subject mention", Inferred: true})
		}
		s.Input.Results[0].Result.Items = append(s.Input.Results[0].Result.Items, it)
	}
	return s
}

// Regression for #3225. A task export must skip request rendering
// while preserving the link that keeps a message off a second card.
func TestTaskActivityStagesWorkWithoutRenderingRequests(t *testing.T) {
	now := requestNow
	todo := requestMessage("note", format.KindTodo, "p2p/lead__builder", "lead", []string{"builder"}, "s1", now.Add(-time.Hour))
	todo.Subject = "Please continue demo-123"
	review := requestMessage("pending", format.KindReviewRequest, "p2p/lead__reviewer", "lead", []string{"reviewer"}, "s1", now.Add(-time.Hour))
	s := messageWorkSnapshot(now, todo, review)
	s.PublishedAt = now
	s.HistoryBaseline = now.Add(-24 * time.Hour)
	bead, _ := Bead("demo-123")
	s.Input.Known = map[string]string{bead.ID: "in_progress"}
	s.Input.Results = append(s.Input.Results, NamedResult{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now, BeadIDs: s.Input.Known, Items: []Item{{
		Ref: bead, State: StateActive, Title: "Existing work", Structural: true,
		Owner: Owner{Kind: OwnerAgent, Session: "s1", Handle: "builder"}, Reason: Reason{Since: now.Add(-2 * time.Hour)},
	}}}})
	populateMessageWorkTasks(&s, now)
	cfg := DefaultConfig()
	summary := s.ProjectSummary(cfg, now, "", Freshness{})
	if len(summary.Requests.Recent) != 2 {
		t.Fatalf("unexpected fixture: %d requests", len(summary.Requests.Recent))
	}
	projection, err := PrepareTaskActivity(s, cfg, Freshness{}, now, TaskActivityOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := projection.plan.model
	if len(got.Requests.Recent) != 0 {
		t.Fatal("task export retained a request view")
	}
	if !reflect.DeepEqual(got.Flow, summary.Flow) {
		t.Fatalf("task stages differ from the board: %v vs %v", got.Flow, summary.Flow)
	}
}

func populateMessageWorkTasks(s *Snapshot, now time.Time) {
	// Project rebuilds committed task facts, not freshly acquired source items.
	for _, result := range s.Input.Results {
		for _, it := range result.Result.Items {
			if it.Ref.Kind == RefForge {
				continue
			}
			alias := it.Ref.String()
			if it.Ref.Kind == RefBead {
				alias = "beads:/work/.beads:" + it.Ref.ID
			}
			s.Tasks[alias] = Task{ID: alias, Title: it.Title, Authority: alias, Aliases: []string{alias}}
			s.Facts[alias] = AliasFact{Alias: alias, Fact: it, ObservedAt: now}
		}
	}
}

func messageWorkProjections(t *testing.T, s Snapshot, now time.Time) (Model, Model) {
	t.Helper()
	populateMessageWorkTasks(&s, now)
	cfg := DefaultConfig()
	full := s.Project(cfg, now, "test")
	watch := projectSnapshotWithIdentities(s, cfg, now, "test", Freshness{}, nil, NewObligationState(), checkProjection, projectIdentityCache{})
	return full, watch
}

func assertMessageWorkParity(t *testing.T, full, watch Model) {
	t.Helper()
	if len(full.openWork) != len(watch.openWork) {
		t.Fatalf("full and incremental open work differ: %+v / %+v", full.openWork, watch.openWork)
	}
	for i := range full.openWork {
		if full.openWork[i].Key != watch.openWork[i].Key || full.openWork[i].obligationKey != watch.openWork[i].obligationKey || full.openWork[i].Kind != watch.openWork[i].Kind || full.openWork[i].Owner != watch.openWork[i].Owner {
			t.Fatalf("full and incremental open work differ: %+v / %+v", full.openWork[i], watch.openWork[i])
		}
	}
	if !reflect.DeepEqual(full.Flow, watch.Flow) {
		t.Fatalf("full and incremental Flow differ:\nfull=%+v\nwatch=%+v", full.Flow, watch.Flow)
	}
	if len(full.Stations) != len(watch.Stations) {
		t.Fatalf("full and incremental seats differ: %+v / %+v", full.Stations, watch.Stations)
	}
	for i := range full.Stations {
		if !reflect.DeepEqual(full.Stations[i].Now, watch.Stations[i].Now) {
			t.Fatalf("full and incremental seat work differ: %+v / %+v", full.Stations, watch.Stations)
		}
	}
}

func assertMessageWorkCounts(t *testing.T, m Model, todoTitle, reviewTitle string) {
	t.Helper()
	counts := map[Stage]int{}
	titles := map[Stage]string{}
	for _, stage := range m.Flow {
		counts[stage.ID] = len(stage.CardIDs) + stage.Omitted
		for _, id := range stage.CardIDs {
			titles[stage.ID] = m.FlowCards()[id].Title
			if m.FlowCards()[id].StageSince.IsZero() {
				t.Errorf("%s card has no request age", id)
			}
		}
	}
	if counts[StageInProgress] != 1 || counts[StageInReview] != 1 || titles[StageInProgress] != todoTitle || titles[StageInReview] != reviewTitle {
		t.Fatalf("Flow counts/titles = %+v %+v; roster=%+v; columns=%+v", counts, titles, m.Roster, m.Columns)
	}
}

func assertMessageWorkSeats(t *testing.T, m Model, todoTitle, reviewTitle string) {
	t.Helper()
	now := map[string]string{}
	cards := m.FlowCards()
	for _, station := range m.Stations {
		now[station.Handle] = summarizeStation(station, cards, m.Config, m.GeneratedAt).Now
	}
	if !strings.Contains(now["builder"], todoTitle) || !strings.Contains(now["reviewer"], reviewTitle) {
		t.Fatalf("seat work = %+v", now)
	}
	for _, seat := range []string{"offseat", "stale"} {
		if now[seat] != "" && now[seat] != "no owned work" {
			t.Errorf("%s owns excluded work: %+v", seat, now)
		}
	}
}
