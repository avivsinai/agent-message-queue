package board

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTeamRepositoryCatalogCannotInvalidateLegacyRoot(t *testing.T) {
	tests := []struct {
		name      string
		catalog   string
		wantValid bool
	}{
		{name: "malformed", catalog: `{"codex":7}`},
		{name: "unknown_harness", catalog: `{"unknown":{"opus":"model"}}`},
		{name: "invalid_alias", catalog: `{"codex":{" bad ":"model"}}`},
		{name: "invalid_model", catalog: `{"codex":{"opus":" bad "}}`},
		{name: "valid", catalog: `{"codex":{"opus":"gpt-5.5"}}`, wantValid: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "board.json")
			raw := []byte(fmt.Sprintf(`{"team":{"roots":[{"name":"example","project_root":"/srv/example","harness":"claude","models":{"opus":"claude-opus-5-5"},"harness_models":%s}]}}`, test.catalog))
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, warnings := LoadConfig(path, "")
			if len(cfg.Board.TeamRoots) != 1 {
				t.Fatalf("legacy root was dropped: %+v, warnings = %v", cfg.Board.TeamRoots, warnings)
			}
			valid := cfg.Board.TeamRoots[0].HarnessModels != nil
			if valid != test.wantValid || (!test.wantValid && len(warnings) != 1) || (test.wantValid && len(warnings) != 0) {
				t.Fatalf("catalog valid = %t, want %t; warnings = %v", valid, test.wantValid, warnings)
			}
		})
	}
}

func TestTeamRepositoryAgyRootLoads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.json")
	raw := []byte(`{"team":{"roots":[{"name":"agy-root","project_root":"/srv/agy","harness":"agy","models":{"pro":"gemini-3-pro"},"launcher_preference":["tmux","commands"]}]}}`)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings := LoadConfig(path, "")
	if len(warnings) != 0 || len(cfg.Board.TeamRoots) != 1 || cfg.Board.TeamRoots[0].Harness != "agy" {
		t.Fatalf("agy root = %+v, warnings = %v", cfg.Board.TeamRoots, warnings)
	}
}

// Review finding: same-folder roots hid every provider except the first root.
func TestMergeNewTeamRepositoriesJoinsSameFolderProviders(t *testing.T) {
	merged := MergeNewTeamRepositories([]TeamRepository{
		{Name: "products", ProjectRoot: "/srv/products", Harness: "claude", Models: map[string]string{"opus": "claude-opus-5-5"},
			DefaultCoders: []string{"opus"}, LauncherPreference: []string{"ghostty", "commands"}},
		{Name: "products-codex", ProjectRoot: "/srv/products", Harness: "codex", Models: map[string]string{"gpt": "gpt-5.5"},
			LauncherPreference: []string{"tmux", "commands"}},
	})
	if len(merged) != 1 {
		t.Fatalf("same-folder repositories = %+v", merged)
	}
	got := merged[0]
	if got.Name != "products" || got.Harness != "claude" || got.Models["opus"] != "claude-opus-5-5" || got.HarnessModels["codex"]["gpt"] != "gpt-5.5" {
		t.Fatalf("merged providers = %+v", got)
	}
	if strings.Join(got.LauncherPreference, ",") != "ghostty,tmux,commands" {
		t.Fatalf("merged launcher order = %v", got.LauncherPreference)
	}
	if strings.Join(got.DefaultCoders, ",") != "opus" {
		t.Fatalf("primary default coders changed: %v", got.DefaultCoders)
	}
}

// Review finding: the view and roots writer disagreed on symlinked path identity.
func TestMergeNewTeamRepositoriesMatchesRootsAddPathIdentity(t *testing.T) {
	parent := t.TempDir()
	projectRoot := filepath.Join(parent, "products")
	if err := os.Mkdir(projectRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	linkedParent := filepath.Join(t.TempDir(), "linked-parent")
	if err := os.Symlink(parent, linkedParent); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	roots := func(second string) []TeamRepository {
		return []TeamRepository{
			{Name: "products", ProjectRoot: projectRoot, Harness: "claude", Models: map[string]string{"opus": "claude-opus-5-5"}},
			{Name: "products-codex", ProjectRoot: second, Harness: "codex", Models: map[string]string{"gpt": "gpt-5.5"}},
		}
	}
	if merged := MergeNewTeamRepositories(roots(filepath.Join(linkedParent, "products"))); len(merged) != 1 || len(merged[0].HarnessModels) != 1 {
		t.Fatalf("symlinked-parent repositories = %+v", merged)
	}
	linkedLeaf := filepath.Join(t.TempDir(), "linked-leaf")
	if err := os.Symlink(projectRoot, linkedLeaf); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if merged := MergeNewTeamRepositories(roots(linkedLeaf)); len(merged) != 2 {
		t.Fatalf("symlinked-leaf repositories = %+v", merged)
	}
}

// Scripts read `amq-board --view newteam` as text and JSON, so the view
// stays a CLI-only view with the same choices, and it never shows a path.
func TestNewTeamCLIFacesKeepChoicesWithoutPaths(t *testing.T) {
	repository := TeamRepository{
		Name: "example", ProjectRoot: "/srv/example-private", Base: "refs/remotes/origin/HEAD",
		Harness: "claude", Models: map[string]string{"sonnet": "claude-sonnet-example", "haiku": "claude-haiku-example"},
		DefaultCoders: []string{"sonnet"}, LauncherPreference: []string{"ghostty", "commands"},
		HarnessModels: map[string]map[string]string{"codex": {"gpt": "gpt-5.5"}, "pi": {"gpt": "openai/gpt-5.5:high"}},
	}
	bare := TeamRepository{Name: "bare", ProjectRoot: "/srv/bare-private", Harness: "codex",
		Models: map[string]string{"gpt": "gpt-5.5"}}
	for index, root := range []TeamRepository{repository, bare} {
		validated, err := ValidateSchema2TeamRepository(root)
		if err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			repository = validated
		} else {
			bare = validated
		}
	}
	spec, err := boardViews.lookup("newteam")
	if err != nil || spec.nav != cliOnly {
		t.Fatalf("newteam view = %+v, %v; want a CLI-only view", spec, err)
	}
	cfg := DefaultConfig()
	cfg.TeamRoots = []TeamRepository{repository, bare}
	model := Model{Config: cfg}
	var text strings.Builder
	spec.text(&text, model)
	fields, err := json.Marshal(spec.JSONFields(model))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\n== New team ==\n", "Repository example · harness claude · lead model: choose one · base refs/remotes/origin/HEAD\n",
		"  Launchers: ghostty.\n", "  claude models:\n    haiku: claude-haiku-example\n", "  codex models:\n", "  pi models:\n",
		"  Default coders: sonnet.\n", "Repository bare · harness codex",
		"  Launchers: No managed launcher is configured for this repository.\n", "  Default coders: not recorded.\n",
		"No coordinator is published; the lead brief has no upward relay command.\n",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("newteam text lacks %q:\n%s", want, text.String())
		}
	}
	for _, want := range []string{`"lead_model":""`, `"mission_max_characters":4000`, `"launchers":[]`, `"default_coders":[]`, `"seat_types":["lead","coder"]`} {
		if !strings.Contains(string(fields), want) {
			t.Errorf("newteam JSON lacks %s: %s", want, fields)
		}
	}
	for name, face := range map[string]string{"text": text.String(), "json": string(fields)} {
		if strings.Contains(face, "-private") {
			t.Errorf("newteam %s shows a repository path: %s", name, face)
		}
	}
	model.Roster = []RosterSession{{Session: "office", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "office", Handle: "coordinator", Role: "coordinator", ValidHandle: true}}}}}
	text.Reset()
	spec.text(&text, model)
	if want := "Coordinator: coordinator in session office; qualifying direct owner messages are relayed upward.\n"; !strings.Contains(text.String(), want) {
		t.Errorf("newteam text with a published coordinator lacks %q:\n%s", want, text.String())
	}
	text.Reset()
	spec.text(&text, Model{Config: DefaultConfig()})
	if !strings.Contains(text.String(), "No repositories are configured. Run amq team new /absolute/path/to/repo in the hub folder") {
		t.Errorf("newteam text without roots = %q", text.String())
	}
}

func TestPublishedCoordinator(t *testing.T) {
	store := noticeStore(t)
	initial, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	coordinator := RosterEntry{Session: "hub", Handle: "coordinator", Role: "coordinator", ValidHandle: true}
	published, err := store.CommitState(t.Context(), Acquisition{ProjectID: initial.ProjectID, Input: Input{Now: now, Results: []NamedResult{
		{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "hub"}}}, Roster: []RosterEntry{coordinator}}},
		{Name: "amq-history", Result: Result{Status: StatusOK, ObservedAt: now}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name     string
		roster   []RosterEntry
		degraded string
		stale    bool
		want     TeamCoordinator
		wantErr  bool
		wantText string
	}{
		{name: "unique coordinator", roster: []RosterEntry{coordinator}, want: TeamCoordinator{Session: "hub", Handle: "coordinator"}},
		{name: "zero coordinators"},
		// Owner review of issue 3022: the refusal named no coordinator and no step.
		{name: "multiple coordinators", roster: []RosterEntry{coordinator, {Session: "other", Handle: "second", Role: "coordinator", ValidHandle: true}}, wantErr: true,
			wantText: "2 coordinators are published: hub/coordinator, other/second; keep one: when every seat of the old session has exited, run in the hub folder, in an owner terminal: amq launch close --session <old session> --stop, then amq session remove <old session>, then amq-board sync"},
		{name: "coordinator without named session", roster: []RosterEntry{{Handle: "coordinator", Role: "coordinator", ValidHandle: true}}, wantErr: true,
			wantText: "the published coordinator route is missing, ambiguous, or invalid"},
		{name: "same handle in two sessions", roster: []RosterEntry{coordinator, {Session: "other", Handle: "coordinator", Role: "coordinator", ValidHandle: true}}, wantErr: true},
		{name: "stale snapshot", roster: []RosterEntry{coordinator}, stale: true, wantErr: true},
		{name: "degraded AMQ source", roster: []RosterEntry{coordinator}, degraded: "amq", wantErr: true},
		{name: "degraded history source", roster: []RosterEntry{coordinator}, degraded: "amq-history", wantErr: true},
		{name: "removed coordinator role", roster: []RosterEntry{{Session: "hub", Handle: "coordinator", Role: "coder", ValidHandle: true}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			sessions := map[string]bool{}
			var sessionInfo []SessionInfo
			for _, seat := range test.roster {
				if !sessions[seat.Session] {
					sessions[seat.Session] = true
					sessionInfo = append(sessionInfo, SessionInfo{Name: seat.Session})
				}
			}
			results := []NamedResult{
				{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{Sessions: sessionInfo}, Roster: test.roster}},
				{Name: "amq-history", Result: Result{Status: StatusOK, ObservedAt: now}},
			}
			for i := range results {
				if results[i].Name == test.degraded {
					results[i].Result.Status = StatusDegraded
					results[i].Result.ReadFailed = true
				}
			}
			state := published
			state.Input.Results = results
			cfg := DefaultConfig()
			at := time.Now().UTC()
			if test.stale {
				cfg.LivenessWindow = time.Nanosecond
				at = at.Add(time.Second)
			}
			route, count, err := PublishedCoordinator(state, cfg, at, "test", store.Freshness())
			if test.wantErr {
				if err == nil {
					t.Fatalf("route = %+v, count = %d, want refusal", route, count)
				}
				if test.wantText != "" && err.Error() != test.wantText {
					t.Fatalf("refusal = %q, want %q", err, test.wantText)
				}
				return
			}
			wantCount := 0
			if test.want != (TeamCoordinator{}) {
				wantCount = 1
			}
			if err != nil || route != test.want || count != wantCount {
				t.Fatalf("route = %+v, count = %d, err = %v; want %+v, %d", route, count, err, test.want, wantCount)
			}
		})
	}
}

func TestNewTeamMissingConfigurationIsExplicit(t *testing.T) {
	model := Model{Config: DefaultConfig()}
	view := newTeam(model.Config.TeamRoots, nil)
	if view.Available || view.Repositories == nil || !strings.Contains(view.Reason, "amq team new /absolute/path/to/repo in the hub folder; it needs no team.roots entry") {
		t.Fatalf("empty New team projection = %+v", view)
	}
	var text strings.Builder
	writeNewTeam(&text, model)
	if !strings.Contains(text.String(), "No repositories are configured. Run amq team new") {
		t.Fatalf("missing configuration text = %q", text.String())
	}
}

func TestSameFolderRepositoryChoices(t *testing.T) {
	first := TeamRepository{Name: "products", ProjectRoot: "/srv/products", Harness: "codex", Models: map[string]string{"gpt": "gpt-5.5"}}
	t.Run("compatible roots merge", func(t *testing.T) {
		merged := MergeNewTeamRepositories([]TeamRepository{first,
			{Name: "products-pi", ProjectRoot: "/srv/products", Harness: "pi", Models: map[string]string{"fast": "openai/gpt-fast", "smart": "openai/gpt-smart"}},
		})
		if len(merged) != 1 {
			t.Fatalf("compatible roots = %+v", merged)
		}
	})
	t.Run("lead model comes from first root", func(t *testing.T) {
		view := newTeam([]TeamRepository{first,
			{Name: "products-fast", ProjectRoot: "/srv/products", Harness: "codex", Models: map[string]string{"fast": "openai/gpt-fast"}},
		}, nil)
		if got := view.Repositories[0].LeadModel; got != "gpt-5.5" {
			t.Fatalf("merged lead model = %q, want original root model", got)
		}
	})
	t.Run("conflicting roots stay separate", func(t *testing.T) {
		for _, second := range []TeamRepository{
			{Name: "other-base", ProjectRoot: "/srv/products", Base: "refs/heads/main", Harness: "codex", Models: map[string]string{"other": "gpt-other"}},
			{Name: "other-model", ProjectRoot: "/srv/products", Harness: "codex", Models: map[string]string{"gpt": "gpt-other"}},
			{Name: "other-primary-catalog", ProjectRoot: "/srv/products", Harness: "pi", Models: map[string]string{"fast": "gpt-other"}, HarnessModels: map[string]map[string]string{"codex": {"gpt": "gpt-other"}}},
		} {
			got := MergeNewTeamRepositories([]TeamRepository{first, second})
			if len(got) != 2 {
				t.Fatalf("incompatible root %s was merged: %+v", second.Name, got)
			}
		}
	})
}
