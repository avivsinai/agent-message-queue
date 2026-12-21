package board

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	view := newTeam(cfg.Board.TeamRoots, nil)
	if view.Available || len(view.Repositories) != 0 {
		t.Fatalf("schema-1 view offers agy root: %+v", view)
	}
}

func TestNewTeamWriterProjectionOffersEveryConfiguredProvider(t *testing.T) {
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
	if !view.WriterAvailable || len(view.WriterRepositories) != 2 || len(view.Repositories) != 1 {
		t.Fatalf("writer/legacy repositories = %+v", view)
	}
	if strings.Join(view.SeatTypes, ",") != "lead,coder" || view.MaxFollowers != TeamCreateMaxFollowers {
		t.Fatalf("writer seat contract = %+v", view)
	}
	if got := view.WriterRepositories[0]; len(got.Harnesses) != 4 || got.Harnesses[0].Harness != "agy" ||
		len(got.Launchers) != 1 || got.Launchers[0] != "ghostty" {
		t.Fatalf("writer catalogs or launchers = %+v", got)
	}
	if got := view.WriterRepositories[1]; len(got.Harnesses) != 1 || got.Harnesses[0].Harness != "agy" || got.Harnesses[0].Models[0].ID != "gemini-3-pro" {
		t.Fatalf("agy writer root = %+v", got)
	}
	legacy, err := json.Marshal(view.Repositories)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(legacy), "agy-root") || !strings.Contains(string(legacy), `"lead_model":"claude-opus-5-5"`) {
		t.Fatalf("legacy projection changed: %s", legacy)
	}
}

// Review finding: New team form review found that a root without a managed launcher returned a null launcher list and no per-root reason.
func TestNewTeamWriterProjectionRootWithoutLauncher(t *testing.T) {
	repository := newTeamTestRepositories()[0]
	repository.LauncherPreference = nil
	validated, err := ValidateSchema2TeamRepository(repository)
	if err != nil {
		t.Fatal(err)
	}
	view := newTeam([]TeamRepository{validated}, nil)
	if len(view.WriterRepositories) != 1 {
		t.Fatalf("writer repositories = %+v", view.WriterRepositories)
	}
	got := view.WriterRepositories[0]
	if got.Launchers == nil || len(got.Launchers) != 0 || !strings.Contains(got.Reason, "managed launcher") {
		t.Fatalf("root without launcher = %+v", got)
	}
	raw, err := json.Marshal(got)
	if err != nil || !strings.Contains(string(raw), `"launchers":[]`) {
		t.Fatalf("empty launchers JSON = %s, %v", raw, err)
	}
}

func TestNewTeamFacesKeepChoicesAndOrder(t *testing.T) {
	cfg := DefaultConfig()
	cfg.TeamRoots = newTeamTestRepositories()
	model := Model{Config: cfg}
	view := newTeam(cfg.TeamRoots, nil)
	if !view.Available || len(view.Repositories) != 1 || view.Repositories[0].LeadModel != "claude-opus-5-5" {
		t.Fatalf("New team projection = %+v", view)
	}
	models := view.Repositories[0].Models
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
	for _, want := range []string{"New team", ">Team name<", ">What should the team do?<", ">Code folder<", "Recent and detected", "Choose another folder", "<legend>Who is on the team</legend>", "Add a seat", "Check and start", "<button type=\"button\" class=\"newteam-cancel\""} {
		next := strings.Index(section, want)
		if next <= at {
			t.Fatalf("New team section order is wrong near %q", want)
		}
		at = next
	}
	for _, want := range []string{"Your words go to the lead as its first message.", "data-folder-browser", "data-folder-recent", "data-folder-root-command", "Coder 1", "Model of follower 1", "claude-sonnet-example", "No coordinator is published.", "0 / 4000 characters", "the lead has your ask. It stays on Requests until the lead closes it."} {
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
	if !strings.Contains(text.String(), "haiku: claude-haiku-example") || !strings.Contains(string(fields), `"lead_model":"claude-opus-5-5"`) || !strings.Contains(string(fields), `"mission_max_characters":4000`) {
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
