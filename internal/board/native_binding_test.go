package board

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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
			Status:             StatusOK,
			NativeScopes:       map[string]NativeScope{key: {Complete: false}},
			UnboundClaudeLists: []ClaudeUnboundList{{Home: home, List: list}},
			Coverage:           Coverage{Unresolved: 1, Detail: UnboundClaudeListGap(testLabelKey, home, list)},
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
	homeRef := publicClaudeBindingRef(testLabelKey, claudeHomeRefSource, home)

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

func TestClaudeBindingRefusesRetiredHomeReference(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	home := nativeBindingHome(t)
	commitUnboundClaudeList(t, store, projectID, home, fixtureClaudeList)
	legacyHome := claudeBindingRef(claudeHomeRefSource, home)
	listRef := claudeBindingRef(claudeTasksSource, fixtureClaudeList)
	currentHome := publicClaudeBindingRef(testLabelKey, claudeHomeRefSource, home)
	if legacyHome == currentHome {
		t.Fatal("retired and current home references must differ")
	}
	wantError := "this ID is from an older board version; use current Claude home reference " + currentHome
	if _, err := store.BindClaudeList(context.Background(), legacyHome, listRef, false); err == nil || err.Error() != wantError {
		t.Fatalf("retired home reference error = %v", err)
	}
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.ClaudeLists) != 0 {
		t.Fatalf("retired reference wrote a binding: %+v", state.ClaudeLists)
	}
	key, err := store.BindClaudeList(context.Background(), currentHome, listRef, false)
	if err != nil {
		t.Fatalf("printed current reference did not bind: %v", err)
	}
	if _, err := store.BindClaudeList(context.Background(), legacyHome, listRef, true); err == nil || err.Error() != wantError {
		t.Fatalf("retired unbind reference error = %v", err)
	}
	state, err = store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := state.ClaudeLists[key]; !ok {
		t.Fatal("retired unbind reference removed the current binding")
	}
	if _, err := store.BindClaudeList(context.Background(), currentHome, listRef, true); err != nil {
		t.Fatalf("printed current reference did not unbind: %v", err)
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
	homeRef := publicClaudeBindingRef(testLabelKey, claudeHomeRefSource, homeB)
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
	unknownHome := publicClaudeBindingRef(testLabelKey, claudeHomeRefSource, nativeBindingHome(t))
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

func TestLegacyClaudePublicationIsSanitizedAcrossPublicFaces(t *testing.T) {
	raw, err := os.ReadFile("testdata/legacy-claude-publication.json")
	if err != nil {
		t.Fatal(err)
	}
	var legacy Snapshot
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatal(err)
	}
	if len(legacy.Input.Results) != 1 || legacy.Input.Results[0].Name != claudeTasksSource {
		t.Fatalf("legacy fixture lost its real Claude result: %+v", legacy.Input.Results)
	}
	snapshot := fixtureNativeTeamSnapshot(t)
	snapshot.Input.Results = append(snapshot.Input.Results, legacy.Input.Results[0])
	snapshot.ClaudeLists = legacy.ClaudeLists
	index := len(snapshot.Input.Results) - 1
	home := legacy.Input.Results[0].Result.Namespace
	unboundList := "61111111-2222-4333-8444-555555555555"
	snapshot.Input.Results[index].Result.NativeScopes[ClaudeListKey(home, unboundList)] = NativeScope{Complete: false}
	snapshot.Input.Results[index].Result.Coverage.Detail += "; future Claude detail 61111111-2222-4333-8444-555555555555"
	privateResult := snapshot.Input.Results[index].Result
	privateBindings, err := json.Marshal(snapshot.ClaudeLists)
	if err != nil {
		t.Fatal(err)
	}

	model := snapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
	if _, err := SelectView(t.Context(), "status", snapshot, &model, false); err != nil {
		t.Fatal(err)
	}
	var public SourceView
	for _, src := range model.Sources {
		if src.Name == claudeTasksSource {
			public = src
		}
	}
	wantUnbound := UnboundClaudeListGap(testLabelKey, home, unboundList)
	if !strings.Contains(public.Coverage.Detail, wantUnbound) || !strings.Contains(public.Coverage.Detail, legacyClaudePublicDetail) || !strings.Contains(public.Detail, "Claude task lists unreadable") || strings.Contains(public.Detail, "permission denied") {
		t.Fatalf("legacy Claude projection is not safely converted: %+v", public)
	}
	if steps, _ := ownerSteps(public); len(steps) != 0 {
		t.Fatalf("legacy text with a known private scope offered a bind command: %+v", steps)
	}
	sanitizedResult := publicClaudeResult(snapshot, snapshot.Input.Results[index])
	if again := publicClaudeResult(snapshot, sanitizedResult); !reflect.DeepEqual(again, sanitizedResult) {
		t.Fatalf("sanitizing sanitized output changed it:\nfirst: %+v\nagain: %+v", sanitizedResult, again)
	}
	if !reflect.DeepEqual(snapshot.Input.Results[index].Result, privateResult) {
		t.Fatal("public projection changed the private legacy result")
	}
	afterBindings, err := json.Marshal(snapshot.ClaudeLists)
	if err != nil || !bytes.Equal(afterBindings, privateBindings) {
		t.Fatal("public projection changed private Claude bindings")
	}

	faces := nativeFaceRenderers(model, snapshot)
	const token, host = "fixture-route-token", "board.fixture:4444"
	var livePage strings.Builder
	if err := writeLiveHTML(&livePage, model, token, ""); err != nil {
		t.Fatal(err)
	}
	pane, err := PaneJSON(model)
	if err != nil {
		t.Fatal(err)
	}
	handler := (&Live{model: model, page: []byte(livePage.String()), paneJSON: pane, windowViews: map[string]liveView{}}).Handler(token, host)
	for _, path := range []string{"/", "/model.json", "/pane.json"} {
		path := path
		faces["served"+path] = func() ([]byte, error) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest("GET", "http://"+host+"/"+token+path, nil))
			if response.Code != 200 {
				t.Errorf("served %s: HTTP %d", path, response.Code)
			}
			return response.Body.Bytes(), nil
		}
	}
	rawValues := []string{
		home, filepath.Join(filepath.Dir(home), "locked-home"),
		"51111111-2222-4333-8444-555555555555", "61111111-2222-4333-8444-555555555555", "91111111-2222-4333-8444-555555555555",
		"41111111-2222-4333-8444-555555555555", "unbound native task list container:000000000000 in container:000000000000", "\x1b", "future Claude detail",
	}
	for name, render := range faces {
		body, err := render()
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		for _, value := range rawValues {
			if bytes.Contains(body, []byte(value)) {
				t.Errorf("%s publishes legacy value %q", name, value)
			}
		}
		if bytes.Contains(body, []byte("bind-claude-list")) {
			t.Errorf("%s derives a bind action from legacy display text", name)
		}
	}
	projections := []struct {
		name    string
		project func() Model
	}{
		{"ProjectSummary", func() Model {
			return snapshot.ProjectSummary(DefaultConfig(), snapshot.PublishedAt, "fixture", Freshness{})
		}},
		{"Project", func() Model { return snapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture") }},
		{"ProjectFresh", func() Model {
			return snapshot.ProjectFresh(DefaultConfig(), snapshot.PublishedAt, "fixture", Freshness{})
		}},
		{"ProjectFreshCached", func() Model {
			return snapshot.ProjectFreshCached(DefaultConfig(), snapshot.PublishedAt, "fixture", Freshness{}, NewRequestMemo())
		}},
		{"ProjectCheck", func() Model { return snapshot.ProjectCheck(DefaultConfig(), snapshot.PublishedAt, Freshness{}) }},
	}
	for _, projection := range projections {
		t.Run(projection.name, func(t *testing.T) {
			projected := projection.project()
			data, err := json.Marshal(projected)
			if err != nil {
				t.Fatal(err)
			}
			problems, err := Check(projected, DefaultConfig(), snapshot.PublishedAt)
			if err != nil {
				t.Fatal(err)
			}
			problemData, err := json.Marshal(PublicProblems(problems, projected))
			if err != nil {
				t.Fatal(err)
			}
			for _, value := range rawValues {
				if bytes.Contains(data, []byte(value)) || bytes.Contains(problemData, []byte(value)) {
					t.Errorf("%s publishes legacy value %q in its model or check problems", projection.name, value)
				}
			}
		})
	}
}

func TestBoundClaudeListMissingDoesNotClaimNoOwnerStep(t *testing.T) {
	source := SourceView{Status: StatusOK, Coverage: Coverage{Detail: BoundClaudeListMissingGap + ClaudeListGapRef(testLabelKey, "claude-tasks", "missing-list")}}
	steps, noStep := ownerSteps(source)
	if noStep || len(steps) != 0 {
		t.Fatalf("bound-list-missing remedy state = steps %+v, noStep %v", steps, noStep)
	}
}

func TestUnboundClaudeListGapIsOpaqueAcrossFaces(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	home := nativeBindingHome(t)
	state := commitUnboundClaudeList(t, store, projectID, home, fixtureClaudeList)
	model := state.Project(DefaultConfig(), state.PublishedAt, "fixture")
	wantRef := "container:" + opaqueContainerRef(claudeTasksSource, fixtureClaudeList).ID
	wantHomeRef := publicClaudeBindingRef(testLabelKey, claudeHomeRefSource, home)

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
