package board

import (
	"encoding/json"
	"io"
	"reflect"
	"sync"
	"testing"
)

const projectionRaceRoot = "/projection/base"
const projectionRaceKey = projectionRaceRoot + "#message"

func projectionRaceMessage() Message {
	return Message{Namespace: projectionRaceRoot, Key: projectionRaceKey, Root: projectionRaceRoot + "/s", Session: "s", ID: "message", Thread: "t",
		Copies: []MessageCopy{{Root: projectionRaceRoot + "/s", Session: "s"}, {Root: projectionRaceRoot + "/o", Session: "o"}}}
}

func projectionRaceItem() Item {
	thread := Ref{Kind: RefAMQMessage, ID: projectionRaceKey}
	return Item{Ref: Ref{Kind: RefAMQMessage, ID: projectionRaceKey}, Thread: &thread,
		Relations: []Relation{{To: Ref{Kind: RefObligation, ID: projectionRaceKey}}}}
}

func projectionRaceCard(id string) Card {
	return Card{ID: id, Title: id,
		Items:            []Item{projectionRaceItem()},
		SourceFacts:      []AliasFact{{Alias: "beads:/projection/repo/.beads:x-1", Fact: projectionRaceItem()}},
		Related:          []Token{{Ref: Ref{Kind: RefAMQMessage, ID: projectionRaceKey}}},
		Attachments:      []Attachment{{Message: projectionRaceMessage()}},
		ModelAttachments: []ModelAttachment{{Unit: EvidenceUnit{MessageKey: projectionRaceKey}}},
		Actions:          []Action{{Argv: []string{"amq-board", "detach", "--task", id, "--message", projectionRaceKey}, Command: "amq-board detach --message " + projectionRaceKey}},
		Aliases:          []string{"beads:/projection/repo/.beads:x-1"},
	}
}

func projectionRaceModel() Model {
	settlement := Settlement{Root: projectionRaceRoot + "/s"}
	return Model{
		labelKey:   testLabelKey,
		Dir:        "/projection/repo",
		Columns:    []ColumnView{{ID: ColumnWaiting, Title: "Waiting", Cards: []Card{projectionRaceCard("c1"), projectionRaceCard("c2")}}},
		Historical: []Card{projectionRaceCard("h1")},
		Forge:      []Card{projectionRaceCard("f1")},
		Catalogue: []TaskCatalogueEntry{{ID: "c1", Title: "c1", Attachments: []string{projectionRaceKey}, AdmissionAnchors: []string{projectionRaceKey, "beads:/projection/repo/.beads:x-1"},
			ModelAttachments: []ModelAttachment{{Unit: EvidenceUnit{MessageKey: projectionRaceKey}}},
			Facts:            []AliasFact{{Alias: "beads:/projection/repo/.beads:x-1", Fact: projectionRaceItem()}}}},
		Inbox: Inbox{
			Items:    []OwnerItem{{ID: projectionRaceKey}},
			Answered: []AnsweredItem{{ID: projectionRaceKey}},
			Decided:  []DecidedRecord{{ID: projectionRaceKey}},
			Older:    &OlderObligations{Owner: []OwnerItem{{ID: projectionRaceKey}}},
		},
		Decisions: DecisionView{Records: []DecisionRecord{{DecidedRecord: DecidedRecord{ID: projectionRaceKey}}}},
		Asks:      []Ask{{Key: projectionRaceKey}},
		Orders:    []StandingOrder{{Key: projectionRaceKey}},
		Requests: RequestView{
			Recent: []Request{{Message: projectionRaceMessage(), ReplacedBy: &RequestRef{ID: projectionRaceKey, Read: &Action{Argv: []string{"amq", "read", "--root", projectionRaceRoot}}},
				Settlement: &settlement, Recipients: []RequestRecipient{{DirectReplies: []string{projectionRaceKey}}}}},
			Older:   []Request{{Message: projectionRaceMessage()}},
			Undated: []Request{{Message: projectionRaceMessage(), Recipients: []RequestRecipient{{DirectReplies: []string{projectionRaceKey}}}}},
		},
		Sources: []SourceView{{Name: "claude-tasks", Detail: UnboundClaudeListGap(testLabelKey, "/projection/home", "list"), Coverage: Coverage{Detail: UnboundClaudeListGap(testLabelKey, "/projection/home", "list")}}},
	}
}

func projectionRaceEverywhere(t *testing.T, m Model) {
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := json.Marshal(m); err != nil {
				t.Error(err)
			}
			_ = publicPathModel(withTestLabelKeyModel(m))
			_ = WriteHTML(io.Discard, m, "")
			_ = WriteTextWithNotice(io.Discard, m, "")
			_ = statusFromModel(m, []Problem{{Request: projectionRaceKey}})
			for _, col := range m.Columns {
				for _, c := range col.Cards {
					_ = PublicCard(m, c)
					_ = WriteCardText(io.Discard, m, c, "")
				}
			}
			for _, v := range boardViews {
				_ = v.JSONFields(m)
				_ = v.WriteText(io.Discard, m)
			}
		}()
	}
	wg.Wait()
}

func TestConcurrentProjectionKeepsHandBuiltModel(t *testing.T) {
	m := projectionRaceModel()
	projectionRaceEverywhere(t, m)
	if want := projectionRaceModel(); !reflect.DeepEqual(m, want) {
		t.Fatalf("projection mutated the shared model:\n got %+v\nwant %+v", m, want)
	}
}

func TestConcurrentProjectionKeepsProjectedModelAndSnapshot(t *testing.T) {
	build := func() (Snapshot, Model) {
		first := requestMessage("shared", "todo", "work-one", "lead", []string{"worker"}, "one", requestNow)
		first.Copies = append(first.Copies, MessageCopy{Root: "/base/two", Session: "two", Agents: []string{"worker"}})
		second := requestMessage("other", "question", "work-two", "lead", []string{"user"}, "two", requestNow)
		state := requestSnapshot(first, second)
		return state, state.Project(DefaultConfig(), requestNow, "test")
	}
	state, m := build()
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = state.Catalogue()
			_, _ = state.ResolvePublicMessageKey(publicMessageKey("/base#shared", testLabelKey))
		}()
	}
	projectionRaceEverywhere(t, m)
	wg.Wait()
	wantState, wantModel := build()
	if !reflect.DeepEqual(state.Messages, wantState.Messages) || !reflect.DeepEqual(state.Tasks, wantState.Tasks) {
		t.Fatal("projection mutated the private snapshot")
	}
	m.GeneratedAt = wantModel.GeneratedAt
	if !reflect.DeepEqual(m, wantModel) {
		t.Fatal("projection mutated the projected model")
	}
}
