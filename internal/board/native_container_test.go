package board

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

// addNativeTaskContainers puts real source-shaped native tasks into a
// snapshot. It returns each task ID and its private Codex/Claude container ID.
func addNativeTaskContainers(t *testing.T, snapshot *Snapshot) map[string]string {
	t.Helper()
	items := []Item{
		{Namespace: "/fixture/codex", Source: "codex-goals", Ref: Ref{Kind: "codex-goal", ID: "119f0000-0000-4000-8000-000000000001"}, Container: "019f0000-0000-7000-8000-000000000001", Title: "fixture Codex goal", State: StateActive, Structural: true},
		{Namespace: "/fixture/claude", Source: "claude-tasks", Ref: Ref{Kind: "claude-task", ID: "1"}, Container: "fixture-private-list-7598", Title: "fixture Claude task", State: StateActive, Structural: true},
	}
	byID := map[string]string{}
	for _, item := range items {
		id, ok := nativeAlias(item.Source, item)
		if !ok {
			t.Fatalf("invalid native fixture: %+v", item)
		}
		snapshot.Tasks[id] = Task{ID: id, Title: item.Title, Fact: item, Authority: id, Aliases: []string{id}}
		snapshot.Facts[id] = AliasFact{Alias: id, Fact: item, ObservedAt: snapshot.PublishedAt}
		byID[id] = item.Container
	}
	return byID
}

func expectedContainerID(raw string) string {
	sum := sha256.Sum256([]byte("container" + raw))
	return hex.EncodeToString(sum[:6])
}

func TestPublicContainerReferencesAreStableAndJoined(t *testing.T) {
	snapshot := fixtureNativeSnapshot()
	ids := addNativeTaskContainers(t, &snapshot)
	model := snapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
	if len(ids) != 2 {
		t.Fatalf("native fixtures = %d, want 2", len(ids))
	}
	for id, raw := range ids {
		want := expectedContainerID(raw)
		var card *Card
		for i := range model.Columns {
			for j := range model.Columns[i].Cards {
				if model.Columns[i].Cards[j].ID == id {
					card = &model.Columns[i].Cards[j]
				}
			}
		}
		if card == nil || len(card.Items) != 1 || len(card.SourceFacts) != 1 || len(card.Related) != 1 {
			t.Fatalf("card %s did not project its native facts: %+v", id, card)
		}
		if card.Related[0].Ref.Kind != "container" || len(card.Related[0].Ref.ID) != 12 {
			t.Fatalf("card %s has an invalid opaque reference: %+v", id, card.Related[0])
		}
		if card.Related[0].Ref.ID != want || card.Items[0].Container != want || card.SourceFacts[0].Fact.Container != want {
			t.Errorf("card %s does not join its opaque item, source fact and related reference", id)
		}
		if snapshot.Tasks[id].Fact.Container != raw || snapshot.Facts[id].Fact.Container != raw {
			t.Errorf("projection changed the private source container for %s", id)
		}
	}

	var catalogue []AliasFact
	for _, entry := range model.Catalogue {
		for _, fact := range entry.Facts {
			for id, raw := range ids {
				if entry.ID == id && len(entry.Facts) == 1 && fact.Fact.Container != expectedContainerID(raw) {
					t.Errorf("catalogue %s leaked a native container", id)
				}
			}
		}
		catalogue = append(catalogue, entry.Facts...)
	}
	if len(catalogue) != 2 {
		t.Fatalf("catalogue facts = %d, want 2", len(catalogue))
	}
	for _, raw := range ids {
		for name, render := range nativeFaceRenderers(model) {
			body, err := render()
			if err != nil {
				t.Fatalf("render %s: %v", name, err)
			}
			if bytes.Contains(body, []byte(raw)) {
				t.Errorf("%s leaks native container %s", name, raw)
			}
		}
	}

	var page bytes.Buffer
	if err := WriteHTML(&page, model, "fixture"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range ids {
		if !strings.Contains(page.String(), "container:"+expectedContainerID(raw)) {
			t.Fatal("the rendered related reference is not visible")
		}
	}
	second := snapshot.Project(DefaultConfig(), snapshot.PublishedAt.Add(time.Hour), "fixture")
	for _, column := range second.Columns {
		for _, card := range column.Cards {
			if got := card.Related[0].Ref.ID; got != expectedContainerID(ids[card.ID]) {
				t.Errorf("reference for %s changed across projections: %s", card.ID, got)
			}
		}
	}
}

func TestPublicContainerItemPreservesPrivateRelations(t *testing.T) {
	const raw = "fixture-private-thread-relation"
	item := Item{Container: raw, Relations: []Relation{
		{Kind: RelationRelated, To: Ref{Kind: RefBead, ID: "public-work"}},
		{Kind: RelationRelated, To: Ref{Kind: "container", ID: raw}},
	}}
	got := publicContainerItem(item)
	want := expectedContainerID(raw)
	if got.Container != want || got.Relations[1].To.ID != want {
		t.Fatalf("native item references differ: %+v", got)
	}
	if item.Container != raw || item.Relations[1].To.ID != raw {
		t.Fatalf("projection changed private item: %+v", item)
	}
	if got.Relations[0].To.ID != "public-work" {
		t.Fatalf("unrelated link changed: %+v", got.Relations[0])
	}
}
