package board

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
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
	homeRef := "container:" + opaqueContainerRef("claude-home", home).ID

	key, err := store.BindClaudeList(context.Background(), homeRef, ref, false)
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

func TestClaudeListBindingRejectsListFromDifferentHome(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	homeA := nativeBindingHome(t)
	homeB := nativeBindingHome(t)
	const otherList = "other-list"
	err := store.Commit(context.Background(), Acquisition{ProjectID: projectID, Input: Input{Results: []NamedResult{{
		Name: claudeTasksSource,
		Result: Result{Status: StatusOK, NativeScopes: map[string]NativeScope{
			ClaudeListKey(homeA, fixtureClaudeList): {Complete: false},
			ClaudeListKey(homeB, otherList):         {Complete: false},
		}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	homeRef := "container:" + opaqueContainerRef(claudeHomeRefSource, homeB).ID
	listRef := "container:" + opaqueContainerRef(claudeTasksSource, fixtureClaudeList).ID
	if _, err := store.BindClaudeList(context.Background(), homeRef, listRef, false); err == nil || !strings.Contains(err.Error(), "unknown Claude container reference") {
		t.Fatalf("cross-home reference error = %v", err)
	}
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.ClaudeLists) != 0 {
		t.Fatalf("cross-home reference wrote a binding: %+v", state.ClaudeLists)
	}
}

func TestClaudeListBindingRejectsMalformedOpaqueHome(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	home := nativeBindingHome(t)
	commitUnboundClaudeList(t, store, projectID, home, fixtureClaudeList)
	listRef := "container:" + opaqueContainerRef(claudeTasksSource, fixtureClaudeList).ID
	if _, err := store.BindClaudeList(context.Background(), "container:../x", listRef, false); err == nil || !strings.Contains(err.Error(), "invalid Claude container reference") {
		t.Fatalf("malformed home error = %v", err)
	}
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.ClaudeLists) != 0 {
		t.Fatalf("malformed home wrote a binding: %+v", state.ClaudeLists)
	}
}

func TestClaudeListBindingRejectsUnknownOpaqueHome(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	home := nativeBindingHome(t)
	commitUnboundClaudeList(t, store, projectID, home, fixtureClaudeList)
	unknownHome := "container:" + opaqueContainerRef("claude-home", nativeBindingHome(t)).ID
	listRef := "container:" + opaqueContainerRef(claudeTasksSource, fixtureClaudeList).ID

	if _, err := store.BindClaudeList(context.Background(), unknownHome, listRef, false); err == nil || !strings.Contains(err.Error(), "unknown Claude home reference") {
		t.Fatalf("unknown home error = %v", err)
	}
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.ClaudeLists) != 0 {
		t.Fatalf("unknown home wrote a binding: %+v", state.ClaudeLists)
	}
}

func TestPublicClaudeBindingCommandExecutesInProject(t *testing.T) {
	dir := t.TempDir()
	amqExe := filepath.Join(dir, "amq")
	boardExe := filepath.Join(dir, "amq-board")
	for _, build := range []struct{ exe, pkg string }{{amqExe, "../../cmd/amq"}, {boardExe, "../../cmd/amq-board"}} {
		if out, err := exec.Command("go", "build", "-o", build.exe, build.pkg).CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", build.pkg, err, out)
		}
	}
	configHome := t.TempDir()
	t.Setenv("HOME", configHome)
	t.Setenv("USERPROFILE", configHome)
	const hostID = "0123456789abcdef0123456789abcdef"
	if err := os.MkdirAll(filepath.Join(configHome, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configHome, ".amq", "board-host-id"), []byte(hostID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := newPublicExecProject(t, amqExe)
	wrapper := "#!/bin/sh\nexec " + Quote([]string{boardExe}) + ` "$@"` + "\n"
	if err := os.WriteFile(filepath.Join(p.binDir, "amq-board"), []byte(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(p.base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(p.base, identity, hostID)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	initial, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	home := nativeBindingHome(t)
	state := commitUnboundClaudeList(t, store, initial.ProjectID, home, fixtureClaudeList)
	model := state.Project(DefaultConfig(), state.PublishedAt, "fixture")
	var action *Action
	for _, source := range model.Sources {
		if source.Name != claudeTasksSource {
			continue
		}
		steps, _ := ownerSteps(source)
		if len(steps) == 1 {
			action = steps[0].Command
		}
	}
	if action == nil {
		t.Fatal("projected source has no binding command")
	}
	out, err := p.runPrinted(t, action.Command, "foreign", "")
	if err != nil {
		t.Fatalf("printed binding command: %v\n%s", err, out)
	}
	wantKey := ClaudeListKey(home, fixtureClaudeList)
	printed := strings.TrimSpace(string(out))
	wantPrinted := PublicClaudeBindingKey(wantKey)
	if printed != wantPrinted || strings.Contains(printed, home) || strings.Contains(printed, fixtureClaudeList) {
		t.Fatalf("binding command output = %q, want public key %q without raw values", out, wantPrinted)
	}
	bound, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got := bound.ClaudeLists[wantKey]; got.Home != home || got.List != fixtureClaudeList {
		t.Fatalf("binding command wrote %+v, want exact private home and list", got)
	}
}

func TestUnboundClaudeListGapIsOpaqueAcrossFaces(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	home := nativeBindingHome(t)
	state := commitUnboundClaudeList(t, store, projectID, home, fixtureClaudeList)
	model := state.Project(DefaultConfig(), state.PublishedAt, "fixture")
	wantRef := "container:" + opaqueContainerRef(claudeTasksSource, fixtureClaudeList).ID
	wantHomeRef := "container:" + opaqueContainerRef("claude-home", home).ID

	for name, render := range nativeFaceRenderers(model, state) {
		body, err := render()
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		if bytes.Contains(body, []byte(fixtureClaudeList)) || bytes.Contains(body, []byte(home)) {
			t.Errorf("%s publishes a raw Claude list or home", name)
		}
	}
	var source SourceView
	for _, candidate := range model.Sources {
		if candidate.Name == claudeTasksSource {
			source = candidate
		}
	}
	if !strings.Contains(source.Coverage.Detail, wantRef) || !strings.Contains(source.Coverage.Detail, wantHomeRef) {
		t.Fatalf("coverage detail lacks opaque references: %q", source.Coverage.Detail)
	}
	steps, noStep := ownerSteps(source)
	if noStep || len(steps) != 1 || steps[0].Command == nil {
		t.Fatalf("opaque binding step missing: steps=%+v noStep=%v", steps, noStep)
	}
	argv := steps[0].Command.Argv
	if got := argv[len(argv)-1]; got != wantRef {
		t.Fatalf("remedy list = %q, want %q", got, wantRef)
	}
	action := steps[0].Command
	if !strings.Contains(action.Label, wantRef) || !strings.Contains(action.Label, wantHomeRef) {
		t.Fatalf("remedy label does not name its opaque objects: %q", action.Label)
	}
	if !strings.Contains(action.Command, "amq env --shell sh") || action.ProjectHint() == "" {
		t.Fatalf("remedy is not project routed: %+v", action)
	}
	for _, value := range append([]string{action.Label, action.Command}, action.Argv...) {
		if strings.Contains(value, fixtureClaudeList) || strings.Contains(value, home) {
			t.Fatalf("remedy leaks a raw native value: %+v", action)
		}
	}
	if _, ok := state.Input.Results[0].Result.NativeScopes[ClaudeListKey(home, fixtureClaudeList)]; !ok {
		t.Fatal("private snapshot lost the raw list needed to resolve the remedy")
	}
}
