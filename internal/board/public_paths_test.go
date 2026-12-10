package board

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestPublicFacesHideBeadAndWorktreePaths(t *testing.T) {
	root := filepath.Join(t.TempDir(), "repo")
	namespace := filepath.Join(root, ".beads")
	worktree := filepath.Join(root, "worktrees", "private-seat")
	alias := "beads:" + namespace + ":demo-1"
	item := Item{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-1"}, Namespace: namespace, Title: "Work", State: StateActive}
	fact := AliasFact{Alias: alias, Fact: item}
	card := Card{ID: "task-1", Title: "Work", Authority: alias, Aliases: []string{alias}, Items: []Item{item}, SourceFacts: []AliasFact{fact}}
	now := time.Now()
	m := Model{
		Dir: root, Project: "fleet", GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(),
		Columns: []ColumnView{{ID: ColumnInFlight, Cards: []Card{card}}}, Historical: []Card{card},
		Catalogue:          []TaskCatalogueEntry{{ID: card.ID, Title: card.Title, Authority: alias, Aliases: []string{alias}, Facts: []AliasFact{fact}}},
		RemovableWorktrees: []RemovableWorktree{{Path: worktree, RemoveCommand: "remove"}},
	}
	for name, render := range nativeFaceRenderers(m) {
		data, err := render()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, private := range []string{root, namespace, worktree, alias} {
			if bytes.Contains(data, []byte(private)) {
				t.Errorf("%s exposes %q", name, private)
			}
		}
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("beads:fleet:demo-1")) || !bytes.Contains(data, []byte(`"path":"private-seat"`)) {
		t.Fatalf("public labels missing: %s", data)
	}
	if got := PublicCard(m, card); got.Authority != "beads:fleet:demo-1" || got.Items[0].Namespace != "fleet" || got.SourceFacts[0].Fact.Namespace != "fleet" {
		t.Fatalf("selected card paths = %+v", got)
	}
	if m.Columns[0].Cards[0].Authority != alias || m.Catalogue[0].Facts[0].Fact.Namespace != namespace || m.RemovableWorktrees[0].Path != worktree {
		t.Fatal("public rendering mutated private model paths")
	}
}

func TestCatalogueLabelsBeadPathsWithoutChangingPrivateFacts(t *testing.T) {
	namespace := filepath.Join(t.TempDir(), "repo", ".beads")
	alias := "beads:" + namespace + ":demo-1"
	fact := AliasFact{Alias: alias, Fact: Item{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-1"}, Namespace: namespace, Title: "Work", State: StateActive}}
	snapshot := Snapshot{
		Input: Input{Results: []NamedResult{{Name: "amq", Result: Result{AMQ: &AMQContext{Project: "fleet"}}}}},
		Tasks: map[string]Task{"task-1": {ID: "task-1", Title: "Work", Authority: alias, Aliases: []string{alias}, AdmissionAnchors: []string{alias, "/base#legacy-message"}}},
		Facts: map[string]AliasFact{alias: fact}, Aliases: map[string]string{alias: "task-1"},
	}
	entries := snapshot.Catalogue()
	if len(entries) != 1 || entries[0].Authority != "beads:fleet:demo-1" || entries[0].Facts[0].Fact.Namespace != "fleet" {
		t.Fatalf("public catalogue = %+v", entries)
	}
	if got := entries[0].AdmissionAnchors[0]; got != "beads:.beads:demo-1" {
		t.Fatalf("public admission anchor = %q, want its own source basename", got)
	}
	if got := entries[0].AdmissionAnchors[1]; got != publicMessageKey("/base#legacy-message") {
		t.Fatalf("public legacy message anchor = %q", got)
	}
	if snapshot.Tasks["task-1"].AdmissionAnchors[1] != "/base#legacy-message" {
		t.Fatal("catalogue changed the private legacy message anchor")
	}
	if snapshot.Tasks["task-1"].Authority != alias || snapshot.Facts[alias].Fact.Namespace != namespace {
		t.Fatal("catalogue changed private source identity")
	}
}

func TestPublicWorktreeLabelsHideNativeAndHomeFolders(t *testing.T) {
	home := filepath.Join(t.TempDir(), "alice")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	const nativeID = "aaaaaaaa-0000-4000-8000-000000000001"
	worktrees := []RemovableWorktree{
		{Path: filepath.Join(home, ".claude", "worktrees", nativeID)},
		{Path: filepath.Join(home, "other", "worktrees", nativeID)},
		{Path: filepath.Join(home, "own-wt")},
	}
	labelRemovableWorktrees(worktrees)
	suffixes := make([]string, len(worktrees))
	for i, worktree := range worktrees {
		_, suffixes[i], _ = strings.Cut(worktree.Label, " · ")
	}
	for i := range worktrees[:2] {
		worktrees[i].RemoveCommand = "remove " + nativeID
	}
	model := Model{RemovableWorktrees: worktrees}
	public := publicPathModel(model)
	for i := range public.RemovableWorktrees[:2] {
		label := public.RemovableWorktrees[i].Label
		if strings.Contains(label, nativeID) || strings.Contains(label, "alice") || !strings.HasPrefix(label, "worktrees/"+opaqueContainerRef("cwd", nativeID).String()) {
			t.Fatalf("native worktree label = %q", label)
		}
		if !strings.HasSuffix(label, " · "+suffixes[i]) {
			t.Fatalf("worktree disambiguation suffix changed: %q", label)
		}
		if public.RemovableWorktrees[i].RemoveCommand != "" {
			t.Fatal("native-ID worktree kept a removal command")
		}
	}
	if got := public.RemovableWorktrees[2].Label; got != "Home/own-wt" {
		t.Fatalf("home worktree label = %q", got)
	}
	twice := publicPathModel(public)
	for i := range public.RemovableWorktrees {
		if twice.RemovableWorktrees[i].Label != public.RemovableWorktrees[i].Label || twice.RemovableWorktrees[i].Path != public.RemovableWorktrees[i].Path {
			t.Fatalf("second projection changed worktree %d: %+v", i, twice.RemovableWorktrees[i])
		}
	}
	for i := range worktrees {
		if strings.Contains(worktrees[i].Label, "container:") || model.RemovableWorktrees[i].Label != worktrees[i].Label {
			t.Fatal("public projection mutated the private worktree label")
		}
	}
}

func TestPublicPageHeaderUsesLabelForEmptyProject(t *testing.T) {
	home := filepath.Join(t.TempDir(), "alice")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	now := time.Now()
	model := Model{Dir: filepath.Join(home, "repo"), Config: DefaultConfig(), GeneratedAt: now, PublishedAt: now}
	var page strings.Builder
	if err := WriteHTML(&page, model, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page.String(), home) || !strings.Contains(page.String(), `<span class="project">repo</span>`) {
		t.Fatalf("empty-project header exposes its directory: %s", page.String())
	}
	raw, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), home) || !strings.Contains(string(raw), `"project":"repo"`) {
		t.Fatalf("empty-project JSON exposes its directory: %s", raw)
	}
}

func TestPublicPathModelIdempotentForUnnamedProject(t *testing.T) {
	root := filepath.Join(t.TempDir(), "repo")
	alias := "beads:" + filepath.Join(root, ".beads") + ":task-1"
	const nativeID = "aaaaaaaa-0000-4000-8000-000000000003"
	nativePath := filepath.Join(root, "sessions", nativeID, "worktree")
	model := Model{
		Dir:                root,
		Catalogue:          []TaskCatalogueEntry{{ID: "task-1", Authority: alias, Aliases: []string{alias}}},
		RemovableWorktrees: []RemovableWorktree{{Path: nativePath, RemoveCommand: "remove " + nativeID}},
	}
	once := publicPathModel(model)
	twice := publicPathModel(once)
	onceJSON, err := json.Marshal(once)
	if err != nil {
		t.Fatal(err)
	}
	twiceJSON, err := json.Marshal(twice)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(onceJSON, twiceJSON) {
		t.Fatalf("second projection changed the public model:\n%s\n%s", onceJSON, twiceJSON)
	}
	if once.Catalogue[0].Authority != "beads:.beads:task-1" || once.RemovableWorktrees[0].RemoveCommand != "" || once.RemovableWorktrees[0].RemoveReason != privateWorktreeIDReason || bytes.Contains(onceJSON, []byte(nativeID)) {
		t.Fatalf("unsafe or non-public projection: %s", onceJSON)
	}
	binding := PublicClaudeBindingKey(ClaudeListKey(filepath.Join(root, ".claude"), "private-list"))
	if got := PublicClaudeBindingKey(binding); got != binding {
		t.Fatalf("second binding projection changed %q to %q", binding, got)
	}
}

func TestPublicClaudeBindingKeyRoundTrip(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	raw, err := store.BindClaudeList(ctx, home, "private-list", false)
	if err != nil {
		t.Fatal(err)
	}
	public := PublicClaudeBindingKey(raw)
	deleted, err := store.UnbindClaudeListKey(ctx, public)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != raw || PublicClaudeBindingKey(deleted) != public {
		t.Fatal("unbind did not return the deleted stored key")
	}
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.ClaudeLists) != 0 {
		t.Fatal("public binding key did not revoke its private binding")
	}

	var collision string
	for _, parent := range []string{"one", "two"} {
		home := filepath.Join(t.TempDir(), parent, "same-home")
		if err := os.MkdirAll(home, 0o700); err != nil {
			t.Fatal(err)
		}
		raw, err := store.BindClaudeList(ctx, home, "shared-list", false)
		if err != nil {
			t.Fatal(err)
		}
		collision = PublicClaudeBindingKey(raw)
	}
	if _, err := store.UnbindClaudeListKey(ctx, collision); err == nil {
		t.Fatal("ambiguous public binding key selected a binding")
	}
	state, err = store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.ClaudeLists) != 2 {
		t.Fatal("ambiguous public binding key changed private state")
	}
}

func TestPublicClaudeBindingKeyHidesHomeAndList(t *testing.T) {
	home := filepath.Join(t.TempDir(), "private-home")
	raw := ClaudeListKey(home, "private-list")
	public := PublicClaudeBindingKey(raw)
	if public == raw || bytes.Contains([]byte(public), []byte(home)) || bytes.Contains([]byte(public), []byte("private-list")) {
		t.Fatalf("public binding key = %q", public)
	}
	var parts [2]string
	if err := json.Unmarshal([]byte(public), &parts); err != nil {
		t.Fatal(err)
	}
	if parts[0] != "private-home" || parts[1] != opaqueContainerRef(claudeTasksSource, "private-list").ID {
		t.Fatalf("public binding parts = %q", parts)
	}
	if got := publicSourceAlias("fleet", "codex-goals:/private/home:goal"); got != "codex-goals:/private/home:goal" {
		t.Fatalf("unrelated native alias changed: %q", got)
	}
}
