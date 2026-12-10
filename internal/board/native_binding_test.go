package board

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func commitUnboundClaudeList(t *testing.T, store Store, projectID, home, list string) Snapshot {
	t.Helper()
	key := ClaudeListKey(home, list)
	err := store.Commit(context.Background(), Acquisition{ProjectID: projectID, Input: Input{Results: []NamedResult{{
		Name: claudeTasksSource,
		Result: Result{
			Status:       StatusOK,
			NativeScopes: map[string]NativeScope{key: {Complete: false}},
			Coverage:     Coverage{Unresolved: 1, Detail: UnboundClaudeListGap(home, list)},
		},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func nativeBindingHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return home
}

func TestClaudeListBindingResolvesOpaqueReference(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	home := nativeBindingHome(t)
	state := commitUnboundClaudeList(t, store, projectID, home, fixtureClaudeList)
	ref := "container:" + opaqueContainerRef(claudeTasksSource, fixtureClaudeList).ID

	key, err := store.BindClaudeList(context.Background(), home, ref, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := ClaudeListKey(home, fixtureClaudeList); key != want {
		t.Fatalf("binding key = %q, want %q", key, want)
	}
	bound, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got := bound.ClaudeLists[key].List; got != fixtureClaudeList {
		t.Fatalf("binding list = %q, want the exact private list", got)
	}
	if len(state.ClaudeLists) != 0 {
		t.Fatal("the unbound fixture unexpectedly had a binding")
	}
}

func TestClaudeListBindingRejectsUnknownOpaqueReference(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	home := nativeBindingHome(t)
	commitUnboundClaudeList(t, store, projectID, home, fixtureClaudeList)

	if _, err := store.BindClaudeList(context.Background(), home, "container:000000000000", false); err == nil || !strings.Contains(err.Error(), "unknown Claude container reference") {
		t.Fatalf("unknown reference error = %v", err)
	}
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.ClaudeLists) != 0 {
		t.Fatalf("unknown reference wrote a binding: %+v", state.ClaudeLists)
	}
}

func TestUnboundClaudeListGapIsOpaqueAcrossFaces(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	home := nativeBindingHome(t)
	state := commitUnboundClaudeList(t, store, projectID, home, fixtureClaudeList)
	model := state.Project(DefaultConfig(), state.PublishedAt, "fixture")
	wantRef := "container:" + opaqueContainerRef(claudeTasksSource, fixtureClaudeList).ID

	for name, render := range nativeFaceRenderers(model, state) {
		body, err := render()
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		if bytes.Contains(body, []byte(fixtureClaudeList)) {
			t.Errorf("%s publishes the native Claude list UUID", name)
		}
	}
	var source SourceView
	for _, candidate := range model.Sources {
		if candidate.Name == claudeTasksSource {
			source = candidate
		}
	}
	if !strings.Contains(source.Coverage.Detail, wantRef) {
		t.Fatalf("coverage detail lacks the opaque reference: %q", source.Coverage.Detail)
	}
	steps, noStep := ownerSteps(source)
	if noStep || len(steps) != 1 || steps[0].Command == nil {
		t.Fatalf("opaque binding step missing: steps=%+v noStep=%v", steps, noStep)
	}
	argv := steps[0].Command.Argv
	if got := argv[len(argv)-1]; got != wantRef {
		t.Fatalf("remedy list = %q, want %q", got, wantRef)
	}
	if strings.Contains(steps[0].Command.Command, fixtureClaudeList) {
		t.Fatalf("remedy leaks the native list: %q", steps[0].Command.Command)
	}
	if _, ok := state.Input.Results[0].Result.NativeScopes[ClaudeListKey(home, fixtureClaudeList)]; !ok {
		t.Fatal("private snapshot lost the raw list needed to resolve the remedy")
	}
}
