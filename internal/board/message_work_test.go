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
		owner := requestMessage("owner-work", format.KindTodo, "p2p/builder__user", "builder", []string{"user"}, "s1", now.Add(-time.Hour))
		owner.Subject = "Owner decision"
		s := messageWorkSnapshot(now, todo, review, off, owner)
		full, watch := messageWorkProjections(t, s, now)
		assertMessageWorkParity(t, full, watch)
		assertMessageWorkCounts(t, full, "Implement message work", "Review message work")

		var text bytes.Buffer
		if err := WriteText(&text, full); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"in progress 1", "in review 1", "Implement message work", "Review message work"} {
			if !strings.Contains(text.String(), want) {
				t.Errorf("text does not contain %q:\n%s", want, text.String())
			}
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
		var page bytes.Buffer
		if err := WriteHTML(&page, full, ""); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"Implement message work", "Review message work"} {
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
		for _, unwanted := range []string{"Off seat work", "Owner decision ·"} {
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
		assertMessageWorkCounts(t, full, "Existing bead", review.Subject)
		for _, c := range full.FlowCards() {
			if c.Stage != "" && messageOnlyCard(c) {
				t.Errorf("linked request opened a second Flow card: %+v", c)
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
	s.Input.Results[0].Result.Roster = append(s.Input.Results[0].Result.Roster, RosterEntry{
		Session: "s1", Handle: "offseat", ValidHandle: true, Counted: true, Doorbell: &SeatDoorbell{ProcessGone: true},
	})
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
			it.Relations = append(it.Relations, Relation{Kind: RelationSameWork, To: forge, Basis: "subject mention", Inferred: true})
		}
		s.Input.Results[0].Result.Items = append(s.Input.Results[0].Result.Items, it)
	}
	return s
}

func messageWorkProjections(t *testing.T, s Snapshot, now time.Time) (Model, Model) {
	t.Helper()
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
	now := map[string]string{}
	cards := m.FlowCards()
	for _, station := range m.Stations {
		now[station.Handle] = summarizeStation(station, cards, m.Config, m.GeneratedAt).Now
	}
	if !strings.Contains(now["builder"], todoTitle) || !strings.Contains(now["reviewer"], reviewTitle) || (now["offseat"] != "" && now["offseat"] != "no owned work") {
		t.Fatalf("seat work = %+v", now)
	}
}
