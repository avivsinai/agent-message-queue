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
	view := newTeam(cfg.Board.TeamRoots, nil)
	if view.Available || len(view.Repositories) != 0 {
		t.Fatalf("schema-1 view offers agy root: %+v", view)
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
	for _, want := range []string{"New team", ">Team name<", ">What should the team do?<", ">Code folder<", "Recent and detected", "Choose another folder", "<legend>Who is on the team</legend>", "Add a coder", "Check and start", "<button type=\"button\" class=\"newteam-cancel\""} {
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
