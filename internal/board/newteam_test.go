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

func newTeamTestRepositories() []TeamRepository {
	return []TeamRepository{{
		Name: "example", ProjectRoot: "/srv/example-private", Base: "refs/remotes/origin/HEAD",
		Harness: "claude", Models: map[string]string{"sonnet": "claude-sonnet-example", "haiku": "claude-haiku-example"},
		DefaultCoders: []string{"sonnet"}, LauncherPreference: []string{"ghostty", "commands"},
	}}
}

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
	// PR #2816 review: an agy-only root disappeared from the form and its
	// initialization stopped the rest of the page script.
	view := newTeam(cfg.Board.TeamRoots, nil)
	if !view.Available || len(view.Repositories) != 1 || view.Repositories[0].Harness != "agy" {
		t.Fatalf("schema-2 form does not offer its agy root: %+v", view)
	}
}

func TestNewTeamProjectionOffersEveryConfiguredProvider(t *testing.T) {
	repository := newTeamTestRepositories()[0]
	repository.HarnessModels = map[string]map[string]string{
		"codex": {"gpt": "gpt-5.5"},
		"agy":   {"pro": "gemini-3-pro"},
		"pi":    {"gpt": "openai/gpt-5.5:high"},
	}
	agy := TeamRepository{Name: "agy-root", ProjectRoot: "/srv/agy", Harness: "agy",
		Models: map[string]string{"pro": "gemini-3-pro"}, LauncherPreference: []string{"tmux", "commands"}}
	for index, root := range []TeamRepository{repository, agy} {
		validated, err := ValidateSchema2TeamRepository(root)
		if err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			repository = validated
		} else {
			agy = validated
		}
	}
	view := newTeam([]TeamRepository{repository, agy}, nil)
	if !view.Available || len(view.Repositories) != 2 {
		t.Fatalf("form repositories = %+v", view)
	}
	if strings.Join(view.SeatTypes, ",") != "lead,coder" || view.MaxCoders != TeamCreateMaxFollowers {
		t.Fatalf("form seat contract = %+v", view)
	}
	if got := view.Repositories[0]; len(got.Harnesses) != 4 || got.Harnesses[0].Harness != "agy" ||
		len(got.Launchers) != 1 || got.Launchers[0] != "ghostty" {
		t.Fatalf("form catalogs or launchers = %+v", got)
	}
	if got := view.Repositories[1]; len(got.Harnesses) != 1 || got.Harnesses[0].Harness != "agy" || got.Harnesses[0].Models[0].ID != "gemini-3-pro" {
		t.Fatalf("agy form root = %+v", got)
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), "agy-root") {
		t.Fatalf("agy root is missing from the form projection: %s", encoded)
	}
	cfg := DefaultConfig()
	cfg.TeamRoots = []TeamRepository{repository, agy}
	var text strings.Builder
	writeNewTeam(&text, Model{Config: cfg})
	for _, want := range []string{
		"Repository example", "Launchers: ghostty.", "claude models:", "codex models:", "agy models:", "pi models:",
		"Repository agy-root", "Launchers: tmux.", "Check and start", "Start this team",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("text face is missing %q:\n%s", want, text.String())
		}
	}
}

// Review finding: same-folder roots hid every provider except the first root.
func TestNewTeamProjectionMergesSameFolderProviders(t *testing.T) {
	view := newTeam([]TeamRepository{
		{Name: "products", ProjectRoot: "/srv/products", Harness: "claude", Models: map[string]string{"opus": "claude-opus-5-5"},
			DefaultCoders: []string{"opus"}, LauncherPreference: []string{"ghostty", "commands"}},
		{Name: "products-codex", ProjectRoot: "/srv/products", Harness: "codex", Models: map[string]string{"gpt": "gpt-5.5"},
			LauncherPreference: []string{"tmux", "commands"}},
	}, nil)
	if len(view.Repositories) != 1 {
		t.Fatalf("same-folder repositories = %+v", view.Repositories)
	}
	got := view.Repositories[0]
	if got.Name != "products" || got.Harness != "claude" || len(got.Harnesses) != 2 ||
		got.Harnesses[0].Harness != "claude" || got.Harnesses[1].Harness != "codex" ||
		got.Harnesses[1].Models[0].ID != "gpt-5.5" {
		t.Fatalf("merged providers = %+v", got)
	}
	if strings.Join(got.Launchers, ",") != "ghostty,tmux" {
		t.Fatalf("merged launcher order = %v", got.Launchers)
	}
	if len(got.DefaultCoders) != 1 || got.DefaultCoders[0] != "opus" {
		t.Fatalf("primary default coders changed: %v", got.DefaultCoders)
	}
}

// Review finding: the view and roots writer disagreed on symlinked path identity.
func TestNewTeamProjectionMatchesRootsAddPathIdentity(t *testing.T) {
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
	view := newTeam(roots(filepath.Join(linkedParent, "products")), nil)
	if len(view.Repositories) != 1 || len(view.Repositories[0].Harnesses) != 2 {
		t.Fatalf("symlinked-parent repositories = %+v", view.Repositories)
	}
	linkedLeaf := filepath.Join(t.TempDir(), "linked-leaf")
	if err := os.Symlink(projectRoot, linkedLeaf); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	view = newTeam(roots(linkedLeaf), nil)
	if len(view.Repositories) != 2 {
		t.Fatalf("symlinked-leaf repositories = %+v", view.Repositories)
	}
}

// A root without a managed launcher keeps an empty launcher list and explains
// why that root cannot start a team.
func TestNewTeamProjectionRootWithoutLauncher(t *testing.T) {
	repository := newTeamTestRepositories()[0]
	repository.LauncherPreference = nil
	validated, err := ValidateSchema2TeamRepository(repository)
	if err != nil {
		t.Fatal(err)
	}
	view := newTeam([]TeamRepository{validated}, nil)
	if len(view.Repositories) != 1 {
		t.Fatalf("form repositories = %+v", view.Repositories)
	}
	got := view.Repositories[0]
	if got.Launchers == nil || len(got.Launchers) != 0 || !strings.Contains(got.Reason, "managed launcher") {
		t.Fatalf("root without launcher = %+v", got)
	}
	raw, err := json.Marshal(got)
	if err != nil || !strings.Contains(string(raw), `"launchers":[]`) {
		t.Fatalf("empty launchers JSON = %s, %v", raw, err)
	}
	cfg := DefaultConfig()
	cfg.TeamRoots = []TeamRepository{validated}
	var text strings.Builder
	writeNewTeam(&text, Model{Config: cfg})
	if !strings.Contains(text.String(), "Launchers: No managed launcher is configured for this repository.") {
		t.Fatalf("text face omitted the launcher reason: %s", text.String())
	}
}

func TestNewTeamFacesKeepChoicesAndOrder(t *testing.T) {
	cfg := DefaultConfig()
	cfg.TeamRoots = newTeamTestRepositories()
	model := Model{Config: cfg}
	view := newTeam(cfg.TeamRoots, nil)
	if !view.Available || len(view.Repositories) != 1 || view.Repositories[0].LeadModel != "" {
		t.Fatalf("New team projection = %+v", view)
	}
	models := view.Repositories[0].Harnesses[0].Models
	if len(models) != 2 || models[0].Alias != "haiku" || models[1].ID != "claude-sonnet-example" {
		t.Fatalf("model choices not deterministic: %+v", models)
	}
	if len(view.Repositories[0].DefaultCoderRows) != 1 || view.Repositories[0].DefaultCoderRows[0].Number != 1 {
		t.Fatal("configured coder number did not start at one")
	}

	var page strings.Builder
	if err := writeLiveHTML(&page, model, "test-authority", ""); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	start, end := strings.Index(html, `id="new-team"`), strings.Index(html, `id="inbox"`)
	if start < 0 || end <= start {
		t.Fatal("New team view is missing from the registered page")
	}
	section := html[start:end]
	for _, unwanted := range []string{"<form", "/srv/example-private"} {
		if strings.Contains(section, unwanted) {
			t.Fatalf("New team leaked authority or used a native form: %q", unwanted)
		}
	}
	at := -1
	for _, want := range []string{"New team", ">Team name<", ">What should the team do?<", ">Code folder<", "Recent and detected", "Choose another folder", "<legend>Who is on the team</legend>", "Add a coder", "Check and start", "<button type=\"button\" class=\"btn newteam-cancel\""} {
		next := strings.Index(section, want)
		if next <= at {
			t.Fatalf("New team section order is wrong near %q", want)
		}
		at = next
	}
	for _, want := range []string{"Your words go to the lead as its first message.", "data-folder-browser", "data-folder-recent", "data-folder-root-command", "Coder 1", "Model of coder 1", "claude-sonnet-example", "No coordinator is published.", "0 / 4000 characters", "the lead has your ask. It stays on Requests until the lead closes it.", "The provider does not support this launch."} {
		if !strings.Contains(section+pageJS, want) {
			t.Errorf("New team is missing %q", want)
		}
	}

	spec, err := boardViews.lookup("newteam")
	if err != nil {
		t.Fatal(err)
	}
	fields, err := json.Marshal(spec.JSONFields(model))
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	writeNewTeam(&text, model)
	for name, raw := range map[string]string{"json": string(fields), "text": text.String(), "page-model": html} {
		if strings.Contains(raw, "/srv/example-private") {
			t.Fatalf("%s exposed a repository path", name)
		}
	}
	// An unavailable default requires a model choice instead of an empty text field.
	if !strings.Contains(text.String(), "haiku: claude-haiku-example") || !strings.Contains(text.String(), "lead model: choose one") ||
		!strings.Contains(string(fields), `"lead_model":""`) || !strings.Contains(string(fields), `"mission_max_characters":4000`) {
		t.Fatalf("text/JSON faces disagree: %s / %s", text.String(), fields)
	}
}

func TestNewTeamLeadsPrimaryNavigationWithoutChangingLanding(t *testing.T) {
	cfg := DefaultConfig()
	cfg.TeamRoots = newTeamTestRepositories()
	var out strings.Builder
	if err := writeLiveHTML(&out, Model{Config: cfg}, "", ""); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	newTeamLink := strings.Index(html, `data-view-link="new-team"`)
	inboxLink := strings.Index(html, `data-view-link="inbox"`)
	if newTeamLink < 0 || inboxLink < newTeamLink || strings.Count(html, `data-view-link="new-team"`) != 1 {
		t.Fatal("New team is not the first and only primary navigation link")
	}
	if !strings.Contains(html, `data-default-view="inbox"`) {
		t.Fatal("New team changed the landing view")
	}
}

func TestNewTeamEmptyDefaultsAreArrays(t *testing.T) {
	repository := newTeamTestRepositories()[0]
	repository.DefaultCoders = nil
	encoded, err := json.Marshal(newTeam([]TeamRepository{repository}, nil))
	if err != nil || !strings.Contains(string(encoded), `"default_coders":[]`) {
		t.Fatalf("empty default coders = %s, %v", encoded, err)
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
	}{
		{name: "unique coordinator", roster: []RosterEntry{coordinator}, want: TeamCoordinator{Session: "hub", Handle: "coordinator"}},
		{name: "zero coordinators"},
		{name: "multiple coordinators", roster: []RosterEntry{coordinator, {Session: "other", Handle: "second", Role: "coordinator", ValidHandle: true}}, wantErr: true},
		{name: "coordinator without named session", roster: []RosterEntry{{Handle: "coordinator", Role: "coordinator", ValidHandle: true}}, wantErr: true},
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
	if view.Available || view.Repositories == nil || !strings.Contains(view.Reason, "amq-board team roots add /absolute/path/to/repo --name my-repo --harness claude") {
		t.Fatalf("empty New team projection = %+v", view)
	}
	var text strings.Builder
	writeNewTeam(&text, model)
	if !strings.Contains(text.String(), "No repositories are configured. Add one:") {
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
