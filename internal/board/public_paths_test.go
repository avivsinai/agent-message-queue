package board

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/presence"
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
		labelKey: testLabelKey,
		Input:    Input{Results: []NamedResult{{Name: "amq", Result: Result{AMQ: &AMQContext{Project: "fleet"}}}}},
		Tasks:    map[string]Task{"task-1": {ID: "task-1", Title: "Work", Authority: alias, Aliases: []string{alias}, AdmissionAnchors: []string{alias, "/base#legacy-message"}}},
		Facts:    map[string]AliasFact{alias: fact}, Aliases: map[string]string{alias: "task-1"},
	}
	entries := snapshot.Catalogue()
	if len(entries) != 1 || entries[0].Authority != "beads:fleet:demo-1" || entries[0].Facts[0].Fact.Namespace != "fleet" {
		t.Fatalf("public catalogue = %+v", entries)
	}
	if got := entries[0].AdmissionAnchors[0]; got != "beads:.beads:demo-1" {
		t.Fatalf("public admission anchor = %q, want its own source basename", got)
	}
	if got := entries[0].AdmissionAnchors[1]; got != publicMessageKey("/base#legacy-message", testLabelKey) {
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
	labelRemovableWorktrees(worktrees, testLabelKey)
	suffixes := make([]string, len(worktrees))
	for i, worktree := range worktrees {
		_, suffixes[i], _ = strings.Cut(worktree.Label, " · ")
	}
	for i := range worktrees[:2] {
		worktrees[i].RemoveCommand = "remove " + nativeID
	}
	model := Model{RemovableWorktrees: worktrees}
	public := publicPathModel(withTestLabelKeyModel(model))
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
	twice := publicPathModel(withTestLabelKeyModel(public))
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

func TestPublicPageTitleHidesEmptyProjectDirectory(t *testing.T) {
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
	if strings.Contains(page.String(), home) || !strings.Contains(page.String(), `<title>AMQ Board - repo</title>`) {
		t.Fatalf("empty-project title exposes its directory or hides its label: %s", page.String())
	}
	raw, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), home) || !strings.Contains(string(raw), `"project":"repo"`) {
		t.Fatalf("empty-project JSON exposes its directory: %s", raw)
	}
}

// Regression for PR 3324 review: the fallback project label must be clean in the browser tab.
func TestEmptyProjectTitleCleansDirectoryLabel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	page := buildPage(Model{Dir: filepath.Join(home, "re\npo")}, "")
	if got, want := page.TabTitle, "AMQ Board - re?po"; got != want {
		t.Fatalf("empty-project tab title = %q, want %q", got, want)
	}
}

func TestPublicProjectionLabelsLegacyCodexHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "legacy-codex-parent", "legacy-codex-home")
	raw := "codex home " + home + " is absent"
	snapshot := Snapshot{Input: Input{Results: []NamedResult{{Name: "codex-goals", Result: Result{
		Status: StatusUnavailable, HomeAbsent: true, Detail: raw,
	}}}}}
	model := snapshot.Project(DefaultConfig(), time.Now(), "test")
	public := publicPathModel(model)
	if got, want := public.Sources[0].Detail, "codex goals could not be read"; got != want {
		t.Fatalf("legacy Codex detail = %q, want %q", got, want)
	}
	for _, private := range []string{home, "legacy-codex-parent"} {
		if strings.Contains(public.Sources[0].Detail, private) {
			t.Errorf("public Codex detail contains private path segment %q", private)
		}
	}
	if model.Sources[0].Detail != raw {
		t.Fatal("public projection changed the private legacy source")
	}
	if again := publicPathModel(public); !reflect.DeepEqual(again, public) {
		t.Fatalf("second projection changed the Codex source: %+v", again.Sources[0])
	}
	data, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(home)) || bytes.Contains(data, []byte("legacy-codex-parent")) {
		t.Fatalf("public JSON contains the legacy Codex home: %s", data)
	}
}

func TestPre1645NativeSourcePublicationIsSafe(t *testing.T) {
	raw, err := os.ReadFile("testdata/legacy_native_sources_pre1645.json")
	if err != nil {
		t.Fatal(err)
	}
	var results []NamedResult
	if err := json.Unmarshal(raw, &results); err != nil {
		t.Fatal(err)
	}
	model := (Snapshot{Input: Input{Results: results}}).Project(DefaultConfig(), time.Now(), "test")
	public := publicPathModel(model)
	for _, source := range public.Sources {
		if source.ReadFailed || source.HomeAbsent {
			t.Fatalf("pre-#1645 fixture unexpectedly has newer flags: %+v", source)
		}
		want := "Claude home unavailable"
		if source.Name == "codex-goals" {
			want = "codex goals could not be read"
		}
		if source.Detail != want {
			t.Errorf("%s legacy detail = %q, want %q", source.Name, source.Detail, want)
		}
	}
	modelJSON, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	paneJSON, err := PaneJSON(model)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(modelJSON, []byte("private-user")) || bytes.Contains(paneJSON, []byte("private-user")) {
		t.Fatalf("real pre-#1645 output leaked its home: model=%s pane=%s", modelJSON, paneJSON)
	}
}

func TestPublicProjectionHidesLegacyNativeHomeErrors(t *testing.T) {
	home := filepath.Join(t.TempDir(), "private-user", ".codex")
	for _, tc := range []struct {
		name, detail, want string
		status             SourceStatus
		readFailed         bool
	}{
		{name: "codex-goals", detail: "lstat " + home + ": permission denied", want: "codex goals could not be read", status: StatusDegraded, readFailed: true},
		{name: "codex-goals", detail: "codex home " + home + " is absent", want: "codex goals could not be read", status: StatusUnavailable},
		{name: "claude-tasks", detail: "Claude home " + home + " is absent", want: "Claude tasks could not be read", status: StatusUnavailable},
		{name: "claude-tasks", detail: "Claude home " + home + " unavailable", want: "Claude tasks could not be read", status: StatusDegraded, readFailed: true},
		{name: "codex-goals", detail: "lstat " + home + ": permission denied", want: "codex goals could not be read", status: StatusDegraded},
		{name: "codex-goals", detail: "format goals_secret.sqlite not supported", want: "codex goals could not be read", status: StatusDegraded},
		{name: "claude-tasks", detail: "Claude home " + home + " unavailable", want: "Claude tasks could not be read", status: StatusDegraded},
	} {
		t.Run(tc.name+tc.want, func(t *testing.T) {
			timeNow := time.Now()
			model := Model{Sources: []SourceView{{Name: tc.name, Detail: tc.detail, Status: tc.status, ReadFailed: tc.readFailed, HomeAbsent: tc.status == StatusUnavailable}}, PublishedAt: timeNow, GeneratedAt: timeNow}
			if got := publicPathModel(model).Sources[0].Detail; got != tc.want {
				t.Fatalf("legacy detail = %q, want %q", got, tc.want)
			}
			modelJSON, err := json.Marshal(model)
			if err != nil {
				t.Fatal(err)
			}
			paneJSON, err := PaneJSON(model)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(modelJSON, []byte("private-user")) || bytes.Contains(paneJSON, []byte("private-user")) {
				t.Fatalf("legacy home reached public output: model=%s pane=%s", modelJSON, paneJSON)
			}
			problems, err := Check(model, DefaultConfig(), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			problemJSON, err := json.Marshal(PublicProblems(problems, Model{labelKey: testLabelKey}))
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(problemJSON, []byte("private-user")) {
				t.Fatalf("legacy home reached Check output: %s", problemJSON)
			}
		})
	}
}

func TestCodexGoalsUnsupportedFormatUsesOnlyNumericVersion(t *testing.T) {
	for _, tc := range []struct {
		file, want string
	}{
		{file: "goals_0.sqlite", want: "format goals_0.sqlite not supported"},
		{file: "goals_2.sqlite", want: "format goals_2.sqlite not supported"},
		{file: "goals_4294967295.sqlite", want: "format goals_4294967295.sqlite not supported"},
		{file: "goals_4294967296.sqlite", want: "codex goals database format is not supported"},
		{file: "goals_002.sqlite", want: "codex goals database format is not supported"},
		{file: "goals_secret.sqlite", want: "codex goals database format is not supported"},
		{file: "goals_.sqlite", want: "codex goals database format is not supported"},
		{file: "goals_" + strings.Repeat("9", 5000) + ".sqlite", want: "codex goals database format is not supported"},
		{file: "goals_" + strings.Repeat("0", 5000) + "2.sqlite", want: "codex goals database format is not supported"},
		{file: "goals_2.sqlite.exe", want: "codex goals database format is not supported"},
		{file: "/private/goals_3.sqlite", want: "format goals_3.sqlite not supported"},
	} {
		if got := CodexGoalsUnsupportedFormat(tc.file); got != tc.want {
			t.Errorf("format detail for %q = %q, want %q", tc.file, got, tc.want)
		}
	}
}

func TestPublicProjectionKeepsOpaqueClaudeDetails(t *testing.T) {
	home := filepath.Join(t.TempDir(), "private-home")
	const list = "private-list"
	listRef := ClaudeListGapRef(testLabelKey, home, list)
	homeRef := ClaudeHomeGapRef(testLabelKey, home)
	details := []string{
		"Claude home " + homeRef + " is absent", "Claude home " + homeRef + " unavailable",
		"Claude task lists unreadable in " + homeRef, UnboundClaudeListGap(testLabelKey, home, list),
		BoundClaudeListMissingGap + listRef, "native list unreadable " + listRef,
		"native task unreadable " + listRef, "native task incomplete " + listRef,
		"native task schema unsupported " + listRef,
	}
	for _, detail := range details {
		model := Model{Sources: []SourceView{{Name: "claude-tasks", Detail: detail}}}
		if got := publicPathModel(model).Sources[0].Detail; got != detail {
			t.Errorf("opaque Claude detail %q became %q", detail, got)
		}
	}
	threeRefs := "native list unreadable " + homeRef + " in " + homeRef + " in " + homeRef
	model := Model{Sources: []SourceView{{Name: "claude-tasks", Detail: threeRefs}}}
	if got := publicPathModel(model).Sources[0].Detail; got != "Claude tasks could not be read" {
		t.Fatalf("three opaque refs were accepted: %q", got)
	}
}

func TestPublicProjectionKeepsNativeSourceFixedText(t *testing.T) {
	for _, detail := range []string{"format goals_2.sqlite not supported", "database freshness 2026-10-24T12:00:00Z", "codex home is absent", SQLite3Missing} {
		now := time.Now()
		model := Model{Sources: []SourceView{{Name: "codex-goals", Detail: detail, Status: StatusDegraded, ReadFailed: true}}, PublishedAt: now, GeneratedAt: now}
		if got := publicPathModel(model).Sources[0].Detail; got != detail {
			t.Fatalf("fixed source text %q became %q", detail, got)
		}
		problems, err := Check(model, DefaultConfig(), now)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(PublicProblems(problems, Model{labelKey: testLabelKey}))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(data, []byte(detail)) {
			t.Fatalf("Check hid fixed source text %q: %s", detail, data)
		}
	}
}

func TestPublicWorktreeCommandIsExactOrHidden(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "wt\u202ecod.exe")
	command, ok := removeWorktreeCommand(root, path)
	if !ok || command == "" || clean(command) == command {
		t.Fatalf("probe command does not change under display cleanup: %q", command)
	}
	now := time.Now()
	model := Model{Dir: root, PublishedAt: now, GeneratedAt: now, RemovableWorktrees: []RemovableWorktree{{Path: path, RemoveCommand: command}}}
	public := publicPathModel(model)
	if public.RemovableWorktrees[0].RemoveCommand != "" || public.RemovableWorktrees[0].RemoveReason != privateWorktreeDisplayReason {
		t.Fatalf("display-unsafe command was not replaced by its reason: %+v", public.RemovableWorktrees[0])
	}
	for name, render := range nativeFaceRenderers(model) {
		data, err := render()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if bytes.Contains(data, []byte(command)) || bytes.Contains(data, []byte(clean(command))) || bytes.Contains(data, []byte("worktree remove")) {
			t.Errorf("%s shows a different removal command: %s", name, data)
		}
	}
	data, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(privateWorktreeDisplayReason)) {
		t.Fatalf("model JSON lost the fixed reason: %s", data)
	}
}

func TestPublicProjectionPreservesEmptyCollections(t *testing.T) {
	model := Model{Usage: &UsageView{Accounts: []AccountUsage{}}, Sources: []SourceView{}}
	public := publicPathModel(model)
	if public.Usage.Accounts == nil || public.Sources == nil {
		t.Fatalf("empty public collections became nil: %+v", public)
	}
	data, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(`"accounts":[]`)) || !bytes.Contains(data, []byte(`"sources":[]`)) {
		t.Fatalf("empty public collections changed JSON shape: %s", data)
	}
	if again := publicPathModel(public); !reflect.DeepEqual(again, public) {
		t.Fatal("second projection changed empty collections")
	}
}

func TestCleanPreservesJoinersAndReplacesTagCharacters(t *testing.T) {
	for _, text := range []string{"👨\u200d💻", "می\u200cخواهم"} {
		if got := clean(text); got != text {
			t.Fatalf("clean changed valid joined text %q to %q", text, got)
		}
	}
	if got := clean("visible\U000e0001hidden"); got != "visible?hidden" {
		t.Fatalf("tag character survived cleaning: %q", got)
	}
}

func TestPublicProjectionCleansLegacyClaudeVersion(t *testing.T) {
	raw := "Claude Code 2.1.\x1b]0;legacy\a\u202eRLO\u2066LRI\u2069PDF\u200bZW\ufeff<script>legacy</script> filesystem"
	snapshot := Snapshot{Input: Input{Results: []NamedResult{{Name: "claude-tasks", Result: Result{
		Status: StatusOK, Version: raw,
	}}}}}
	model := snapshot.Project(DefaultConfig(), time.Now(), "test")
	public := publicPathModel(model)
	if got, want := public.Sources[0].Version, clean(raw); got != want {
		t.Fatalf("legacy Claude version = %q, want clean value %q", got, want)
	}
	if model.Sources[0].Version != raw {
		t.Fatal("public projection changed the private legacy version")
	}
	if again := publicPathModel(public); !reflect.DeepEqual(again, public) {
		t.Fatal("second projection changed the Claude version")
	}
	data, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("<script>")) {
		t.Fatalf("JSON emitted literal markup: %s", data)
	}
	var decoded Model
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if got, want := decoded.Sources[0].Version, clean(raw); got != want {
		t.Fatalf("decoded Claude version = %q, want clean value %q", got, want)
	}
	for _, r := range []rune{'\x1b', '\a', '\u202e', '\u2066', '\u2069', '\u200b', '\ufeff'} {
		if strings.ContainsRune(decoded.Sources[0].Version, r) {
			t.Errorf("decoded Claude version retains unsafe character %U", r)
		}
	}
}

func TestPublicProjectionIdempotent(t *testing.T) {
	root := filepath.Join(t.TempDir(), "repo")
	namespace := filepath.Join(root, ".beads", "beads.db")
	alias := "beads:" + namespace + ":task-1"
	rawKey := filepath.Join(root, ".agent-mail") + "#msg-1"
	claudeNamespace := ClaudeListKey(filepath.Join(root, ".claude"), "private-list")
	const nativeID = "aaaaaaaa-0000-4000-8000-000000000003"
	item := Item{Source: "beads", Ref: Ref{Kind: RefBead, ID: "task-1"}, Namespace: namespace}
	claudeItem := Item{Source: claudeTasksSource, Ref: Ref{Kind: "claude-task", ID: "task-1"}, Namespace: claudeNamespace, Container: "private-list"}
	fact := AliasFact{Alias: alias, Fact: item}
	card := Card{
		ID: "task-1", Authority: alias, Aliases: []string{alias, claudeTasksSource + ":" + claudeNamespace + ":task-1"},
		Items: []Item{item, claudeItem}, SourceFacts: []AliasFact{fact},
		Actions:          []Action{{Argv: []string{"amq", "reply", "--message", rawKey}}},
		ModelAttachments: []ModelAttachment{{Unit: EvidenceUnit{MessageKey: rawKey}}},
		Related:          []Token{{Ref: Ref{Kind: RefAMQMessage, ID: rawKey}}},
	}
	worktrees := []RemovableWorktree{
		{Path: filepath.Join(root, ".worktrees", "kit"), RemoveCommand: "git worktree remove -- ./.worktrees/kit"},
		{Path: filepath.Join(root, "sessions", nativeID, "worktree"), RemoveCommand: "remove " + nativeID},
		{Path: filepath.Join(root, ".worktrees", "control"), RemoveCommand: "bad\x1bcommand"},
	}
	labelRemovableWorktrees(worktrees, testLabelKey)
	for _, test := range []struct {
		name, project, dir, namespace string
	}{
		{name: "named", project: "fleet", dir: root, namespace: "fleet"},
		{name: "unnamed", dir: root, namespace: "beads.db"},
		{name: "empty", namespace: "beads.db"},
	} {
		t.Run(test.name, func(t *testing.T) {
			activity := &presence.HookActivity{State: "running", SessionID: "native-session", SourceGeneration: "native-generation"}
			model := Model{
				Dir: test.dir, Project: test.project, Config: DefaultConfig(),
				Columns: []ColumnView{{ID: ColumnInFlight, Cards: []Card{card}}}, Historical: []Card{card}, Forge: []Card{card},
				Catalogue:          []TaskCatalogueEntry{{ID: "task-1", Authority: alias, Aliases: []string{alias}, AdmissionAnchors: []string{alias, rawKey}, Facts: []AliasFact{fact}, Attachments: []string{rawKey}}},
				RemovableWorktrees: worktrees,
				Asks:               []Ask{{Key: rawKey}}, Orders: []StandingOrder{{Key: rawKey}},
				Requests: RequestView{Recent: []Request{{Message: Message{Namespace: filepath.Join(root, ".agent-mail"), Key: rawKey, Root: filepath.Join(root, ".agent-mail"), ID: "msg-1"}}}},
				Inbox:    Inbox{Items: []OwnerItem{{ID: rawKey}}},
				Stations: []Station{{Session: "seat", HookActivity: activity, ModelStop: ModelStop{SessionID: "native-session", Model: "private-model"}}},
				Usage: &UsageView{
					ModelStops: map[string]boardusage.PiModelStop{"native-session": {}}, ListedIDs: map[string][]string{"claude": {"native-session"}},
					Fleet: []Usage{{Window: "7d", In: 7}}, FleetModels: []ModelUsage{{Model: "model", Harness: "claude", Usage: []Usage{{Window: "7d", In: 7}}}},
					Accounts: []AccountUsage{{Key: "claude:private", ActiveHomes: []string{root}, Workers: []WorkerUsage{{Session: "seat", Sessions: []string{"native-session"}}}}},
				},
			}
			model = withTestLabelKeyModel(model)
			raw, err := json.Marshal(model)
			if err != nil {
				t.Fatal(err)
			}
			projected, err := json.Marshal(publicPathModel(withTestLabelKeyModel(model)))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(raw, projected) {
				t.Fatalf("second projection changed public JSON:\n%s\n%s", raw, projected)
			}
			once := publicPathModel(withTestLabelKeyModel(model))
			for name, got := range map[string]string{
				"column item":     once.Columns[0].Cards[0].Items[0].Namespace,
				"historical item": once.Historical[0].Items[0].Namespace,
				"forge item":      once.Forge[0].Items[0].Namespace,
				"source fact":     once.Columns[0].Cards[0].SourceFacts[0].Fact.Namespace,
				"catalogue fact":  once.Catalogue[0].Facts[0].Fact.Namespace,
			} {
				if got != test.namespace {
					t.Errorf("%s namespace = %q, want %q", name, got, test.namespace)
				}
			}
			wantAlias := "beads:" + test.namespace + ":task-1"
			if once.Columns[0].Cards[0].Authority != wantAlias || once.Historical[0].Authority != wantAlias || once.Forge[0].Authority != wantAlias || once.Catalogue[0].Authority != wantAlias {
				t.Errorf("first-pass aliases are not public: %s", raw)
			}
			if once.Inbox.Items[0].ID != publicMessageKey(rawKey, testLabelKey) || once.Requests.Recent[0].Message.Key != publicMessageKey(rawKey, testLabelKey) {
				t.Errorf("first-pass message keys are not public: %s", raw)
			}
			for _, worktree := range once.RemovableWorktrees {
				if hasControl(worktree.RemoveCommand) || strings.Contains(worktree.RemoveCommand, nativeID) {
					t.Errorf("unsafe worktree command: %+v", worktree)
				}
			}
			for _, private := range []string{nativeID, "native-session", "native-generation", "private-model"} {
				if bytes.Contains(raw, []byte(private)) {
					t.Errorf("public JSON contains %q: %s", private, raw)
				}
			}
			binding := PublicClaudeBindingKey(ClaudeListKey(filepath.Join(root, ".claude"), "private-list"))
			if got := PublicClaudeBindingKey(binding); got != binding {
				t.Errorf("second binding projection changed %q to %q", binding, got)
			}
			publicActivity := publicHookActivity(activity)
			if publicActivity.SessionID != "" || publicActivity.SourceGeneration != "" || !reflect.DeepEqual(publicHookActivity(publicActivity), publicActivity) {
				t.Errorf("hook activity projection is not public and idempotent: %+v", publicActivity)
			}
			publicUsage := publicUsageView(testLabelKey, model.Usage)
			if len(publicUsage.ModelStops) != 0 || len(publicUsage.ListedIDs) != 0 || len(publicUsage.Accounts[0].Workers[0].Sessions) != 0 || !reflect.DeepEqual(publicUsageView(testLabelKey, publicUsage), publicUsage) {
				t.Errorf("usage projection is not public and idempotent: %+v", publicUsage)
			}
		})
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
