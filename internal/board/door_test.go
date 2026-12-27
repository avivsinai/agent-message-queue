package board

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

// The whole slice on a projected snapshot: a one-way-door bead carries its
// plain line, its owner word and the door mark on Flow; the blocking
// question that names it folds the task's own Inbox row; with no answered
// question the check raises door_without_go once; the owner's answer closes
// it. An open bead with the native human label is itself an Inbox row.
// One happy path per rule of the acceptance, through Build/Project and the
// page template.
func TestCardPlainLineOwnerAndDoor(t *testing.T) {
	const questionContext = `{"decision":{"options":[{"label":"Go"},{"label":"Not yet"}],"door":"one-way","blocking":true,"if_later":"the door waits"},"task_ref":"demo-9"}`
	now := requestNow
	newDoorBead := func(state State) Item {
		ref, _ := Bead("demo-9")
		return Item{Source: "beads", Namespace: "/work/.beads", Ref: ref, Title: "The card names owner and door", State: state, Structural: true,
			Owner:     Owner{Kind: OwnerAgent, Handle: "lead", Display: "lead"},
			Reason:    Reason{Field: "status", Text: "bead assigned, not started", Since: now.Add(-2 * time.Hour)},
			BeadCards: &BeadCards{Door: DoorOneWay, PlainLine: "Every card says what it is, who owns it, and whether it can be undone."},
			Evidence:  []Evidence{{Field: "status", Value: "open"}},
		}
	}
	newQuestion := func() Message {
		ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", now.Add(-time.Hour))
		if err := json.Unmarshal([]byte(questionContext), &ask.Context); err != nil {
			t.Fatal(err)
		}
		return ask
	}
	problemsOf := func(m Model) []Problem {
		m.PublishedAt = now
		m.Stale = false
		problems, err := Check(m, DefaultConfig(), now)
		if err != nil {
			t.Fatal(err)
		}
		return problems
	}
	doorProblems := func(m Model) int {
		n := 0
		for _, p := range problemsOf(m) {
			if p.Kind == ProblemDoorWithoutGo {
				n++
			}
		}
		return n
	}

	t.Run("ready card folds into its one-way question", func(t *testing.T) {
		s := requestSnapshot()
		alias := "beads:/work/.beads:demo-9"
		s.Tasks["task-door"] = Task{ID: "task-door", Title: "The card names owner and door", Authority: alias, Aliases: []string{alias}}
		s.Facts[alias] = AliasFact{Alias: alias, Fact: newDoorBead(StateQueued), ObservedAt: now}
		ask := newQuestion()
		s.Messages[ask.Key] = ask
		m := s.Project(DefaultConfig(), now, "test")
		// One Inbox row: the question, with the door mark. The task folded.
		if len(m.Inbox.Items) != 1 {
			t.Fatalf("inbox items = %+v, want only the question", m.Inbox.Items)
		}
		if m.Inbox.Items[0].Door != DoorOneWay || m.Inbox.Items[0].Kind != "question" {
			t.Fatalf("item = %+v, want the one-way question", m.Inbox.Items[0])
		}
		// The Flow card shows the plain line, the owner word and the mark.
		cards := m.FlowCards()
		found := false
		for _, stage := range m.Flow {
			if stage.ID != StageReady {
				continue
			}
			for _, id := range stage.CardIDs {
				c := cards[id]
				if c.Summary != "Every card says what it is, who owns it, and whether it can be undone." {
					t.Errorf("card summary = %q, want the plain line", c.Summary)
				}
				strip := summarizeFlow(c, now)
				if strip.Owner != "lead" {
					t.Errorf("owner word = %q, want the agent handle", strip.Owner)
				}
				if strip.Door != DoorOneWay {
					t.Errorf("door = %q, want the one-way mark", strip.Door)
				}
				found = true
			}
		}
		if !found {
			t.Fatalf("no Ready card for the bead: %+v", m.Flow)
		}
		// Ready is not yet review: no floor problem.
		if n := doorProblems(m); n != 0 {
			t.Fatalf("door problems on a Ready card = %d, want 0", n)
		}
		page := &strings.Builder{}
		if err := WriteHTML(page, m, "amq-board --html"); err != nil {
			t.Fatalf("WriteHTML failed on the one-way card: %v", err)
		}
		if !strings.Contains(page.String(), "One-way door") || !strings.Contains(page.String(), `class="mark mark-door"`) {
			t.Errorf("page lost the door mark")
		}
		// The web board has no Work card; the flow text view shows the plain line.
		if !strings.Contains(flowText(t, m), "Every card says what it is, who owns it, and whether it can be undone.") {
			t.Errorf("the flow text lost the plain line")
		}
		var text strings.Builder
		if err := WriteText(&text, m); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text.String(), "[One-way door]") {
			t.Errorf("text lost the door mark:\n%s", text.String())
		}
	})

	t.Run("in review without an answered question raises door_without_go once", func(t *testing.T) {
		s := requestSnapshot()
		alias := "beads:/work/.beads:demo-9"
		s.Tasks["task-door"] = Task{ID: "task-door", Title: "The card names owner and door", Authority: alias, Aliases: []string{alias}}
		fact := newDoorBead(StateQueued)
		ask := newQuestion()
		s.Messages[ask.Key] = ask
		// An open non-draft pull request the bead records as the same work
		// holds the card In review.
		prRef, _ := GitHubRepoRef("acme/app", 42)
		fact.Relations = []Relation{{Kind: RelationSameWork, To: prRef, Basis: "external_ref"}}
		s.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
		pr := Item{Ref: prRef, Title: "the pull request", State: StateActive,
			Evidence: []Evidence{{Field: "type", Value: ForgePullRequest, Text: "PR #42"}, {Field: "createdAt", At: now.Add(-time.Hour)}}}
		s.Input.Results = append(s.Input.Results, NamedResult{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{pr}}})
		m := s.Project(DefaultConfig(), now, "test")
		if n := doorProblems(m); n != 1 {
			t.Fatalf("door_without_go = %d, want exactly 1: %+v", n, problemsOf(m))
		}
		// Verified raw evidence never answers a one-way-door question.
		proof := instruction.Capture{Schema: instruction.CaptureSchema, Type: "terminal_capture",
			CapturedAt: now.Format(time.RFC3339Nano), BodySHA256: instruction.Digest("go"),
			Source: instruction.Source{Channel: instruction.ChannelTerminal, Harness: "pi", NativeSession: "session-1",
				Seat: "lead", RootNamespace: "/base", TargetID: "pi:lead", Instance: "pi-1",
				EventID: "captured-go", Method: "input.interactive"}}
		record := instruction.Record{ID: "/base#captured-go", Namespace: "/base", MessageID: "captured-go",
			Words: "go", Kind: format.KindEvent, Type: "terminal_capture", Created: proof.CapturedAt, Capture: &proof}
		if got := record.Verify(); !got.OwnerVerified {
			t.Fatalf("capture fixture did not verify: %#v", got)
		}
		captured := requestMessage("captured-go", format.KindEvent, instruction.CaptureThread, reservedHuman, []string{"lead"}, "s1", now, "ask")
		captured.Body = "go"
		captured.Context = map[string]any{instruction.CaptureContext: proof}
		answeredDoorCount := func() int {
			_, _, _, _, answered, _ := s.projectAsksAndDoors(time.Time{})
			return len(answered)
		}
		before := answeredDoorCount()
		s.Messages[captured.Key] = captured
		if got := answeredDoorCount(); got != before {
			t.Fatalf("verified raw capture answered %d door questions", got)
		}

		// The owner's answer closes the question; the problem leaves.
		answer := requestMessage("answer", "answer", "p2p/lead__user", reservedHuman, []string{"lead"}, "s1", now, "ask")
		answer.Refs = []string{"ask"}
		s.Messages[answer.Key] = answer
		m2 := s.Project(DefaultConfig(), now, "test")
		if n := doorProblems(m2); n != 0 {
			t.Fatalf("door_without_go after the answer = %d, want 0: %+v", n, problemsOf(m2))
		}
	})

	// Gate review, 2026-11-29: a requester withdrawing or settling its own
	// question closed the obligation, and the old test counted that as the
	// owner's go, silencing door_without_go. Only the owner's answer counts.
	t.Run("requester withdrawal is not the owner's go", func(t *testing.T) {
		s := requestSnapshot()
		alias := "beads:/work/.beads:demo-9"
		s.Tasks["task-door"] = Task{ID: "task-door", Title: "The card names owner and door", Authority: alias, Aliases: []string{alias}}
		fact := newDoorBead(StateQueued)
		ask := newQuestion()
		s.Messages[ask.Key] = ask
		prRef, _ := GitHubRepoRef("acme/app", 42)
		fact.Relations = []Relation{{Kind: RelationSameWork, To: prRef, Basis: "external_ref"}}
		s.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
		pr := Item{Ref: prRef, Title: "the pull request", State: StateActive,
			Evidence: []Evidence{{Field: "type", Value: ForgePullRequest, Text: "PR #42"}, {Field: "createdAt", At: now.Add(-time.Hour)}}}
		s.Input.Results = append(s.Input.Results, NamedResult{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{pr}}})
		withdrawn := requestMessage("withdrawn", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", now, "ask")
		withdrawn.Labels = []string{"withdrawn"}
		s.Messages[withdrawn.Key] = withdrawn
		m := s.Project(DefaultConfig(), now, "test")
		if n := doorProblems(m); n != 1 {
			t.Fatalf("requester withdrawal cleared door_without_go: %+v", problemsOf(m))
		}
		settled := requestMessage("settled", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", now, "ask")
		settled.Labels = []string{"settled-through"}
		delete(s.Messages, withdrawn.Key)
		s.Messages[settled.Key] = settled
		m2 := s.Project(DefaultConfig(), now, "test")
		if n := doorProblems(m2); n != 1 {
			t.Fatalf("requester settlement cleared door_without_go: %+v", problemsOf(m2))
		}
	})

	t.Run("instruction lifecycle is not an owner answer", func(t *testing.T) {
		s := requestSnapshot()
		alias := "beads:/work/.beads:demo-9"
		s.Tasks["task-door"] = Task{ID: "task-door", Title: "The card names owner and door", Authority: alias, Aliases: []string{alias}}
		fact := newDoorBead(StateQueued)
		ask := newQuestion()
		s.Messages[ask.Key] = ask
		prRef, _ := GitHubRepoRef("acme/app", 42)
		fact.Relations = []Relation{{Kind: RelationSameWork, To: prRef, Basis: "external_ref"}}
		s.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
		pr := Item{Ref: prRef, Title: "the pull request", State: StateActive,
			Evidence: []Evidence{{Field: "type", Value: ForgePullRequest, Text: "PR #42"}, {Field: "createdAt", At: now.Add(-time.Hour)}}}
		s.Input.Results = append(s.Input.Results, NamedResult{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{pr}}})
		capture := requestMessage("capture-go", "event", "owner-instructions", reservedHuman, []string{reservedHuman}, "s1", now)
		capture.Body = "Go"
		s.Messages[capture.Key] = capture
		promotion := requestMessage("promote-go", "event", "owner-instructions", reservedHuman, []string{reservedHuman}, "s1", now.Add(time.Second), "capture-go")
		s.Messages[promotion.Key] = promotion
		done := requestMessage("done-go", "event", "owner-instructions", "coder", []string{reservedHuman}, "s1", now.Add(2*time.Second), "capture-go", "promote-go")
		s.Messages[done.Key] = done
		m := s.Project(DefaultConfig(), now, "test")
		if n := doorProblems(m); n != 1 {
			t.Fatalf("captured go, promotion and done cleared the door gate: %+v", problemsOf(m))
		}
	})

	t.Run("human-labelled bead is an Inbox row", func(t *testing.T) {
		s := requestSnapshot()
		s.BaseRoot = "/base"
		s.Input.Known = map[string]string{"demo-7": "open"}
		s.Input.Results = append(s.Input.Results, NamedResult{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now, Namespace: "/work/.beads"}})
		ref, _ := Bead("demo-7")
		alias := "beads:/work/.beads:demo-7"
		fact := Item{Source: "beads", Namespace: "/work/.beads", Ref: ref, Title: "The owner renames the default", State: StateNeedsHuman, Structural: true,
			Owner:     Owner{Kind: OwnerHuman, Display: "you"},
			Reason:    Reason{Field: "labels", Text: "this task is yours to do", Since: now.Add(-time.Hour)},
			BeadCards: &BeadCards{Human: true, Door: DoorOneWay, PlainLine: "Rename the default once; no user has it yet."},
		}
		s.Tasks["task-human"] = Task{ID: "task-human", Title: fact.Title, Authority: alias, Aliases: []string{alias}}
		s.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
		m := s.Project(DefaultConfig(), now, "test")
		if len(m.Inbox.Items) != 1 {
			t.Fatalf("inbox items = %+v, want the human-labelled bead", m.Inbox.Items)
		}
		it := m.Inbox.Items[0]
		if it.Kind != "bead" || it.Bead != "demo-7" {
			t.Fatalf("item = %+v, want the bead row", it)
		}
		if it.Read == nil {
			t.Fatalf("no show-bead command on the human row: %+v", it)
		}
		if it.Door != DoorOneWay {
			t.Fatalf("the human row lost the one-way mark: %+v", it)
		}
	})
}
