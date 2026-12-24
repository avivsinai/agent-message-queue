package board

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	fixtureConfigHome = "/fixture/private-config-home"
	fixtureClaudeHome = fixtureConfigHome + "/.claude"
	fixtureCodexHome  = fixtureConfigHome + "/.codex"
	fixtureClaudeList = "7d8a830d-73af-48ed-9ff0-27ee71ea9826"
)

// addNativeTaskContainers adds native facts with the same split as admission:
// an opaque task ID, a raw source alias, and the source-shaped namespace.
func addNativeTaskContainers(t *testing.T, snapshot *Snapshot) map[string]string {
	t.Helper()
	t.Setenv("HOME", fixtureConfigHome)
	items := []Item{
		{Namespace: fixtureCodexHome, Source: "codex-goals", Ref: Ref{Kind: "codex-goal", ID: "119f0000-0000-4000-8000-000000000001"}, Container: "019f0000-0000-7000-8000-000000000001", Title: "fixture Codex goal", State: StateActive, Structural: true},
		{Namespace: ClaudeListKey(fixtureClaudeHome, fixtureClaudeList), Source: claudeTasksSource, Ref: Ref{Kind: "claude-task", ID: "1"}, Container: fixtureClaudeList, Title: "fixture Claude task", State: StateActive, Structural: true},
	}
	byID := map[string]string{}
	for i, item := range items {
		alias, ok := nativeAlias(item.Source, item)
		if !ok {
			t.Fatalf("invalid native fixture: %+v", item)
		}
		id := fmt.Sprintf("task-%032x", i+1)
		snapshot.Tasks[id] = Task{ID: id, Title: item.Title, Fact: item, Authority: alias, Aliases: []string{alias}, AdmissionAnchors: []string{alias}}
		snapshot.Facts[alias] = AliasFact{Alias: alias, Fact: item, ObservedAt: snapshot.PublishedAt}
		snapshot.Anchors[alias] = id
		snapshot.Aliases[alias] = id
		snapshot.Input.Results = append(snapshot.Input.Results, NamedResult{Name: item.Source, Result: Result{
			Status: StatusOK, ObservedAt: snapshot.PublishedAt,
			NativeScopes: map[string]NativeScope{item.Namespace: {Complete: true}},
		}})
		byID[alias] = item.Container
	}
	return byID
}

func legacyContainerID(source, raw string) string {
	sum := sha256.Sum256([]byte("container\x00" + source + "\x00" + raw))
	return hex.EncodeToString(sum[:6])
}

func expectedContainerID(source, raw string) string {
	if (source == "codex-goals" || source == claudeTasksSource) && !ValidHarnessID(raw) {
		return publicContainerRef(testLabelKey, source, raw).ID
	}
	return legacyContainerID(source, raw)
}

func TestPublicContainerReferencesAreStableAndJoined(t *testing.T) {
	snapshot := fixtureNativeSnapshot()
	ids := addNativeTaskContainers(t, &snapshot)
	model := snapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
	once, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	publicContainerReferences(&model)
	twice, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(once, twice) {
		t.Fatal("public container projection changed on its second pass")
	}
	if !reflect.DeepEqual(model.Catalogue, snapshot.Catalogue()) {
		t.Fatal("direct catalogue and model catalogue use different public projections")
	}
	catalogueJSON, err := json.Marshal(snapshot.Catalogue())
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range ids {
		if bytes.Contains(catalogueJSON, []byte(raw)) {
			t.Errorf("direct catalogue JSON leaks a native container")
		}
	}
	if len(ids) != 2 {
		t.Fatalf("native fixtures = %d, want 2", len(ids))
	}
	for alias, raw := range ids {
		taskID := snapshot.Aliases[alias]
		source := snapshot.Facts[alias].Fact.Source
		want := expectedContainerID(source, raw)
		var card *Card
		for i := range model.Columns {
			for j := range model.Columns[i].Cards {
				if model.Columns[i].Cards[j].ID == taskID {
					card = &model.Columns[i].Cards[j]
				}
			}
		}
		if card == nil || len(card.Items) != 1 || len(card.SourceFacts) != 1 || len(card.Related) != 1 {
			t.Fatalf("card %s did not project its native facts: %+v", taskID, card)
		}
		if card.Related[0].Ref.Kind != "container" || len(card.Related[0].Ref.ID) != 12 {
			t.Fatalf("card %s has an invalid opaque reference: %+v", taskID, card.Related[0])
		}
		if card.Related[0].Ref.ID != want || card.Items[0].Container != want || card.SourceFacts[0].Fact.Container != want {
			t.Errorf("card %s does not join its opaque item, source fact and related reference", taskID)
		}
		if snapshot.Tasks[taskID].Fact.Container != raw || snapshot.Facts[alias].Fact.Container != raw {
			t.Errorf("projection changed the private source container for %s", taskID)
		}
	}

	var catalogue []AliasFact
	for _, entry := range model.Catalogue {
		for _, fact := range entry.Facts {
			for alias, raw := range ids {
				if entry.ID == snapshot.Aliases[alias] && len(entry.Facts) == 1 && fact.Fact.Container != expectedContainerID(fact.Fact.Source, raw) {
					t.Errorf("catalogue %s leaked a native container", snapshot.Aliases[alias])
				}
			}
		}
		catalogue = append(catalogue, entry.Facts...)
	}
	if len(catalogue) != 2 {
		t.Fatalf("catalogue facts = %d, want 2", len(catalogue))
	}
	for _, raw := range ids {
		for name, render := range nativeFaceRenderers(model, snapshot) {
			body, err := render()
			if err != nil {
				t.Fatalf("render %s: %v", name, err)
			}
			if bytes.Contains(body, []byte(raw)) {
				t.Errorf("%s leaks native container %s", name, raw)
			}
		}
	}

	// The web board has no Work card; the text fact sheet is the card face.
	for alias, raw := range ids {
		source := snapshot.Facts[alias].Fact.Source
		card, ok := model.FlowCards()[snapshot.Aliases[alias]]
		if !ok {
			t.Fatalf("no card for %s", alias)
		}
		if sheet := cardText(t, model, card); !strings.Contains(sheet, "related: container:"+expectedContainerID(source, raw)) {
			t.Fatalf("the rendered related reference is not visible:\n%s", sheet)
		}
	}
	second := snapshot.Project(DefaultConfig(), snapshot.PublishedAt.Add(time.Hour), "fixture")
	for _, column := range second.Columns {
		for _, card := range column.Cards {
			if len(card.Items) != 1 || len(card.Related) != 1 {
				t.Fatalf("unexpected fixture card on repeated projection: %+v", card)
			}
			raw := snapshot.Tasks[card.ID].Fact.Container
			if got := card.Related[0].Ref.ID; got != expectedContainerID(card.Items[0].Source, raw) {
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
	got := publicContainerItem(item, testLabelKey)
	want := expectedContainerID(item.Source, raw)
	if got.Container != want || got.Relations[1].To.ID != want {
		t.Fatalf("native item references differ: %+v", got)
	}
	if item.Container != raw || item.Relations[1].To.ID != raw {
		t.Fatalf("projection changed private item: %+v", item)
	}
	if got.Relations[0].To.ID != "public-work" {
		t.Fatalf("unrelated link changed: %+v", got.Relations[0])
	}
	if twice := publicContainerItem(got, testLabelKey); !reflect.DeepEqual(twice, got) {
		t.Fatalf("second item projection changed a relation: first %+v second %+v", got, twice)
	}
}

func TestPublicContainerCardPreservesOpaqueRelated(t *testing.T) {
	const raw = "fixture-private-thread-relation"
	opaque := opaqueContainerRef("", raw).ID
	model := withTestLabelKeyModel(Model{Columns: []ColumnView{{Cards: []Card{{
		Items: []Item{{Source: "codex-goals", Container: raw}},
		Related: []Token{
			{Ref: Ref{Kind: "container", ID: opaque}},
			{Ref: Ref{Kind: RefBead, ID: "public-work"}},
		},
	}}}}})
	publicContainerReferences(&model)
	related := model.Columns[0].Cards[0].Related
	if related[0].Ref.ID != opaque {
		t.Fatalf("already opaque card relation changed: %q", related[0].Ref.ID)
	}
	if related[1].Ref.ID != "public-work" {
		t.Fatalf("unrelated card link changed: %+v", related[1])
	}
	first := model
	publicContainerReferences(&model)
	if !reflect.DeepEqual(model, first) {
		t.Fatalf("second card projection changed a relation: first %+v second %+v", first, model)
	}
}

// All-string markers intentionally invalidate native state and join keys.
// These valid source-shaped records exercise the actual alias path and prove
// that the private list ID cannot escape through that valid projection.
func TestPublicClaudeListReferencesUseValidSourceShape(t *testing.T) {
	for _, test := range []struct {
		name       string
		historical bool
	}{{"current", false}, {"historical", true}} {
		t.Run(test.name, func(t *testing.T) {
			snapshot := fixtureNativeSnapshot()
			ids := addNativeTaskContainers(t, &snapshot)
			alias := ""
			for id, raw := range ids {
				if raw == fixtureClaudeList {
					alias = id
				}
			}
			if alias == "" {
				t.Fatal("Claude fixture was not admitted")
			}
			taskID := snapshot.Aliases[alias]
			if test.historical {
				fact := snapshot.Facts[alias]
				fact.Missing = true
				snapshot.Facts[alias] = fact
			}
			before, err := snapshotBytes(&snapshot)
			if err != nil {
				t.Fatal(err)
			}
			model := snapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
			after, err := snapshotBytes(&snapshot)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("public projection changed private snapshot bytes")
			}
			var cards []Card
			if test.historical {
				cards = model.Historical
			} else {
				for _, column := range model.Columns {
					cards = append(cards, column.Cards...)
				}
			}
			var card *Card
			for i := range cards {
				if cards[i].ID == taskID {
					card = &cards[i]
				}
			}
			wantID := expectedContainerID(claudeTasksSource, fixtureClaudeList)
			wantNamespace := claudeTasksSource + ":" + expectedContainerID(claudeTasksSource, ClaudeListKey(fixtureClaudeHome, fixtureClaudeList))
			wantAlias := wantNamespace + ":1"
			if card == nil || card.Authority != wantAlias {
				t.Fatalf("Claude card did not project the opaque alias: %+v", card)
			}
			if got := card.Aliases; len(got) != 1 || got[0] != wantAlias {
				t.Fatalf("Claude aliases = %q, want %q", got, wantAlias)
			}
			if len(card.Items) != 1 || len(card.SourceFacts) != 1 ||
				card.Items[0].Container != wantID || card.SourceFacts[0].Fact.Container != wantID ||
				card.Items[0].Namespace != wantNamespace || card.SourceFacts[0].Fact.Namespace != wantNamespace ||
				card.SourceFacts[0].Alias != wantAlias {
				t.Fatalf("Claude namespace or fact still uses its private list: %+v", card)
			}
			var entry *TaskCatalogueEntry
			for i := range model.Catalogue {
				if model.Catalogue[i].ID == taskID {
					entry = &model.Catalogue[i]
				}
			}
			if entry == nil || entry.Authority != wantAlias {
				t.Fatalf("catalogue did not project the opaque authority: %+v", entry)
			}
			if got := entry.Aliases; len(got) != 1 || got[0] != wantAlias {
				t.Fatalf("catalogue aliases = %q, want %q", got, wantAlias)
			}
			if got := entry.AdmissionAnchors; len(got) != 1 || got[0] != wantAlias {
				t.Fatalf("catalogue admission anchors = %q, want %q", got, wantAlias)
			}
			private := snapshot.Tasks[taskID]
			if private.Authority != alias || private.Aliases[0] != alias || private.AdmissionAnchors[0] != alias ||
				snapshot.Facts[alias].Fact.Namespace != ClaudeListKey(fixtureClaudeHome, fixtureClaudeList) {
				t.Fatal("public projection modified the private task or source fact")
			}
			for name, render := range nativeFaceRenderers(model, snapshot) {
				data, err := render()
				if err != nil {
					t.Fatalf("render %s: %v", name, err)
				}
				if bytes.Contains(data, []byte(fixtureClaudeList)) {
					t.Errorf("%s published a native Claude list UUID", name)
				}
				if bytes.Contains(data, []byte(fixtureConfigHome)) {
					t.Errorf("%s published a native config home", name)
				}
			}
		})
	}
}

func TestNativeConfigHomeStaysOutOfEveryPublicFace(t *testing.T) {
	snapshot := fixtureNativeSnapshot()
	addNativeTaskContainers(t, &snapshot)
	for name, render := range nativeFaceRenderers(snapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture"), snapshot) {
		data, err := render()
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		if bytes.Contains(data, []byte(fixtureConfigHome)) {
			t.Errorf("%s published the planted native config home", name)
		}
	}
}

// Regression: list-only namespace hashes merged equal list IDs from distinct
// config homes. Public aliases must retain their source-instance identity.
func TestClaudeNamespacesBindConfigHome(t *testing.T) {
	firstRaw := ClaudeListKey(fixtureClaudeHome, fixtureClaudeList)
	secondRaw := ClaudeListKey(fixtureConfigHome+"/other/.claude", fixtureClaudeList)
	first, firstOK := opaqueNativeNamespace(claudeTasksSource, firstRaw)
	second, secondOK := opaqueNativeNamespace(claudeTasksSource, secondRaw)
	if !firstOK || !secondOK || first == second {
		t.Fatalf("same-named lists from different homes collided: %q %q", first, second)
	}
	firstAlias := opaqueContainerAlias(claudeTasksSource + ":" + firstRaw + ":1")
	secondAlias := opaqueContainerAlias(claudeTasksSource + ":" + secondRaw + ":1")
	if firstAlias == secondAlias {
		t.Fatalf("public aliases lost the config-home identity: %q", firstAlias)
	}
	for _, public := range []string{first, second, firstAlias, secondAlias} {
		if strings.Contains(public, fixtureConfigHome) || strings.Contains(public, fixtureClaudeList) {
			t.Fatalf("public native namespace disclosed its source identity: %q", public)
		}
	}
}

func TestOpaqueContainerRefIncludesSourceKind(t *testing.T) {
	codex := opaqueContainerRef("codex-goals", fixtureClaudeList).ID
	claude := opaqueContainerRef(claudeTasksSource, fixtureClaudeList).ID
	if codex == claude {
		t.Fatalf("same raw ID collided across source kinds: %q", codex)
	}
	if codex != legacyContainerID("codex-goals", fixtureClaudeList) ||
		claude != legacyContainerID(claudeTasksSource, fixtureClaudeList) {
		t.Fatal("opaque reference does not use the source-qualified hash")
	}
}
