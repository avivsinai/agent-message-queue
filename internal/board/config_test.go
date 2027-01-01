package board

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Bead agent-message-queue-8m79. On main one bad key in the file silenced
// every other: the typed decoder returned an error, readRawConfig returned
// false, the whole file was skipped and liveness_window was lost. The fix
// decodes per key so the bad one alone is warned about.
// LoadConfig refusals and silences in one table: one bad key is refused
// alone with valid keys kept; a file that is not JSON as a whole keeps the
// typed reader's defaults-plus-one-warning behaviour; unknown keys stay
// silent; a valid provider shape parses half of every documented key.
func TestLoadConfigRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		body  string
		check func(t *testing.T, cfg FileConfig, warnings []string)
	}{
		{"bad providers value", `{"liveness_window":"5m","providers":["bad"]}`, oneBadKeyChecks("providers")},
		{"bad nested forge member", `{"liveness_window":"5m","forges":{"github":{"ttl":123}}}`, oneBadKeyChecks("forges")},
		{"bad sources object", `{"liveness_window":"5m","sources":{"beads":"yes","github":false}}`, oneBadKeyChecks("sources")},
		// Bead agent-message-queue-qxxr: all three timing keys were ignored
		// by the hand-written decoder list despite having struct tags.
		{"timing keys apply", `{"ready_grace":"30m","dialog_wait":"10m","decided_window":"48h","answer_hold":"20s","owner_question_reminder":"48h"}`, func(t *testing.T, cfg FileConfig, warnings []string) {
			if cfg.Board.ReadyGrace != 30*time.Minute || cfg.Board.DialogWait != 10*time.Minute || cfg.Board.DecidedWindow != 48*time.Hour || cfg.Board.AnswerHold != 20*time.Second || cfg.Board.OwnerQuestionReminder != 48*time.Hour {
				t.Fatalf("timing settings = (%v, %v, %v, %v, %v), want (30m, 10m, 48h, 20s, 48h)", cfg.Board.ReadyGrace, cfg.Board.DialogWait, cfg.Board.DecidedWindow, cfg.Board.AnswerHold, cfg.Board.OwnerQuestionReminder)
			}
			if len(warnings) != 0 {
				t.Fatalf("valid timing keys warned: %v", warnings)
			}
		}},
		{"answer hold allows immediate sending", `{"answer_hold":"0s"}`, func(t *testing.T, cfg FileConfig, warnings []string) {
			if cfg.Board.AnswerHold != 0 || len(warnings) != 0 {
				t.Fatalf("answer_hold = %v, warnings = %v; want immediate without a warning", cfg.Board.AnswerHold, warnings)
			}
		}},
		{"negative answer hold keeps the default", `{"answer_hold":"-1s"}`, func(t *testing.T, cfg FileConfig, warnings []string) {
			if cfg.Board.AnswerHold != 15*time.Second || len(warnings) != 1 || !strings.Contains(warnings[0], "answer_hold") {
				t.Fatalf("answer_hold = %v, warnings = %v; want the 15s default and one refusal", cfg.Board.AnswerHold, warnings)
			}
		}},
		{"answer hold above ten minutes keeps the default", `{"answer_hold":"25d"}`, func(t *testing.T, cfg FileConfig, warnings []string) {
			if cfg.Board.AnswerHold != 15*time.Second || len(warnings) != 1 || !strings.Contains(warnings[0], "answer_hold") {
				t.Fatalf("answer_hold = %v, warnings = %v; want the 15s default and one refusal", cfg.Board.AnswerHold, warnings)
			}
		}},
		{"zero owner question reminder disables", `{"owner_question_reminder":"0s"}`, func(t *testing.T, cfg FileConfig, warnings []string) {
			if cfg.Board.OwnerQuestionReminder != 0 || len(warnings) != 0 {
				t.Fatalf("owner_question_reminder = %v, warnings = %v; want disabled without a warning", cfg.Board.OwnerQuestionReminder, warnings)
			}
		}},
		{"negative owner question reminder is refused", `{"owner_question_reminder":"-1s"}`, func(t *testing.T, cfg FileConfig, warnings []string) {
			if cfg.Board.OwnerQuestionReminder != 0 || len(warnings) != 1 || !strings.Contains(warnings[0], "owner_question_reminder") {
				t.Fatalf("owner_question_reminder = %v, warnings = %v", cfg.Board.OwnerQuestionReminder, warnings)
			}
		}},
		{"invalid json uses defaults", `not json`, func(t *testing.T, cfg FileConfig, warnings []string) {
			if cfg.Board.LivenessWindow == 5*time.Minute {
				t.Fatal("invalid JSON should keep the default LivenessWindow")
			}
		}},
		{"unknown keys stay silent", `{"mystery":42,"liveness_window":"3m"}`, func(t *testing.T, cfg FileConfig, warnings []string) {
			if cfg.Board.LivenessWindow != 3*time.Minute {
				t.Fatalf("liveness_window = %v, want 3m", cfg.Board.LivenessWindow)
			}
			for _, w := range warnings {
				if strings.Contains(w, "mystery") {
					t.Fatalf("warning names an unknown key: %q", w)
				}
			}
		}},
		{"unknown page is refused", `{"liveness_window":"5m","pages":["inbox","mystery"]}`, oneBadKeyChecks("pages")},
		{"duplicate page is refused", `{"liveness_window":"5m","pages":["inbox","inbox"]}`, oneBadKeyChecks("pages")},
		{"empty page set is refused", `{"liveness_window":"5m","pages":[]}`, oneBadKeyChecks("pages")},
		{"CLI-only page is refused", `{"liveness_window":"5m","pages":["next"]}`, oneBadKeyChecks("pages")},
		{"CLI-only landing is refused", `{"liveness_window":"5m","landing_view":"next"}`, oneBadKeyChecks("landing_view")},
		{"landing must be listed", `{"liveness_window":"5m","pages":["inbox"],"landing_view":"orders"}`, oneBadKeyChecks("landing_view")},
		{"navigation layout is ignored", `{"liveness_window":"5m","nav_layout":"rail"}`, func(t *testing.T, cfg FileConfig, warnings []string) {
			if len(warnings) != 0 {
				t.Fatalf("retired nav_layout warned: %v", warnings)
			}
		}},
		{"valid page selection", `{"pages":["team","orders","inbox"],"landing_view":"team","nav_layout":"sidebar"}`, func(t *testing.T, cfg FileConfig, warnings []string) {
			if len(warnings) != 0 {
				t.Fatalf("valid page settings warned: %v", warnings)
			}
			if strings.Join(cfg.Board.Pages, ",") != "team,orders,inbox" || cfg.Board.LandingView != "team" {
				t.Fatalf("page settings = %+v", cfg.Board)
			}
		}},
		{"display title applies", `{"title":"Team board"}`, func(t *testing.T, cfg FileConfig, warnings []string) {
			if cfg.Board.DisplayTitle != "Team board" || len(warnings) != 0 {
				t.Fatalf("display settings = %+v, warnings = %v", cfg.Board, warnings)
			}
		}},
		{"title rejects a newline", `{"liveness_window":"5m","title":"a\nb"}`, oneBadKeyChecks("title")},
		{"title rejects more than 80 characters", `{"liveness_window":"5m","title":"` + strings.Repeat("x", 81) + `"}`, oneBadKeyChecks("title")},
		{"title rejects display controls", `{"liveness_window":"5m","title":"a\u202eb"}`, oneBadKeyChecks("title")},
		{"valid provider shape", func() string {
			b, _ := json.Marshal(map[string]any{"providers": []map[string]any{{"name": "demo", "exec": "/bin/true", "args": []string{"--one"}}}})
			return string(b)
		}(), func(t *testing.T, cfg FileConfig, warnings []string) {
			if len(cfg.Providers) != 1 || cfg.Providers[0].Name != "demo" {
				t.Fatalf("Providers = %v, want one named demo", cfg.Providers)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "board.json")
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, warnings := LoadConfig(path, "")
			tc.check(t, cfg, warnings)
		})
	}
	t.Run("project zero overrides user reminder", func(t *testing.T) {
		dir := t.TempDir()
		userPath := filepath.Join(dir, "user.json")
		projectPath := filepath.Join(dir, "project.json")
		if err := os.WriteFile(userPath, []byte(`{"owner_question_reminder":"48h"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(projectPath, []byte(`{"owner_question_reminder":"0s"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, warnings := LoadConfig(userPath, projectPath)
		if cfg.Board.OwnerQuestionReminder != 0 || len(warnings) != 0 {
			t.Fatalf("owner_question_reminder = %v, warnings = %v; want project override off", cfg.Board.OwnerQuestionReminder, warnings)
		}
	})
}

func TestLoadConfigDisplaySettingsAreUserOwned(t *testing.T) {
	dir := t.TempDir()
	user := filepath.Join(dir, "user.json")
	project := filepath.Join(dir, "project.json")
	if err := os.WriteFile(user, []byte(`{"title":"User board"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(project, []byte(`{"title":"Project board","appearance":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings := LoadConfig(user, project)
	if cfg.Board.DisplayTitle != "User board" {
		t.Fatalf("project display settings replaced user values: %+v", cfg.Board)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "title may be set only in the user file") {
		t.Fatalf("project display warnings = %v", warnings)
	}
}

func TestLoadConfigFollowOwnItemsIsUserOwned(t *testing.T) {
	dir := t.TempDir()
	user, project := filepath.Join(dir, "user.json"), filepath.Join(dir, "project.json")
	write := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, fmt.Appendf(nil, `{"forges":{"github":{"follow_own_items_in":%q}}}`, value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(project, dir)
	cfg, warnings := LoadConfig(user, project)
	if cfg.FollowOwnItemsIn != "" || len(warnings) != 1 || !strings.Contains(warnings[0], "follow_own_items_in may be set only in the user file") {
		t.Fatalf("project value = %q, warnings = %v", cfg.FollowOwnItemsIn, warnings)
	}
	write(user, "relative/project")
	if cfg, warnings := LoadConfig(user, ""); cfg.FollowOwnItemsIn != "" || len(warnings) != 1 || !slices.Contains(cfg.RejectedKeys, "follow_own_items_in") {
		t.Fatalf("relative value = %q, warnings = %v", cfg.FollowOwnItemsIn, warnings)
	}
	write(user, dir)
	if cfg, warnings := LoadConfig(user, ""); cfg.FollowOwnItemsIn != dir || cfg.FollowOwnItemsPrivate || len(warnings) != 0 {
		t.Fatalf("user value = %q, private = %v, warnings = %v", cfg.FollowOwnItemsIn, cfg.FollowOwnItemsPrivate, warnings)
	}
	if err := os.WriteFile(project, []byte(`{"forges":{"github":{"follow_own_items_private":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, warnings := LoadConfig(user, project); cfg.FollowOwnItemsPrivate || len(warnings) != 1 || !strings.Contains(warnings[0], "follow_own_items_private may be set only in the user file") {
		t.Fatalf("project private = %v, warnings = %v", cfg.FollowOwnItemsPrivate, warnings)
	}
	if err := os.WriteFile(user, fmt.Appendf(nil, `{"forges":{"github":{"follow_own_items_in":%q,"follow_own_items_private":true}}}`, dir), 0o600); err != nil {
		t.Fatal(err)
	}
	live := &Live{Load: func() (FileConfig, []string) { return LoadConfig(user, "") }, Logf: func(string, ...any) {}}
	if cfg := live.ReloadConfig(); !cfg.FollowOwnItemsPrivate || cfg.FollowOwnItemsIn != dir {
		t.Fatalf("initial private reload = %+v", cfg)
	}
	// A refused edit keeps the last good follow_own_items_private value.
	if err := os.WriteFile(user, []byte(`{"forges":{"github":{"follow_own_items_private":"yes"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg := live.ReloadConfig(); !cfg.FollowOwnItemsPrivate || cfg.FollowOwnItemsIn != dir {
		t.Fatalf("refused edit replaced last good config: %+v", cfg)
	}
	// A valid edit hot-reloads back to false.
	if err := os.WriteFile(user, fmt.Appendf(nil, `{"forges":{"github":{"follow_own_items_in":%q,"follow_own_items_private":false}}}`, dir), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg := live.ReloadConfig(); cfg.FollowOwnItemsPrivate {
		t.Fatalf("valid edit did not hot-reload follow_own_items_private to false")
	}
}

func TestLoadConfigTeamRootsAreUserOwned(t *testing.T) {
	dir := t.TempDir()
	user := filepath.Join(dir, "user.json")
	project := filepath.Join(dir, "project.json")
	body := `{
	  "team": {"roots": [{
	    "name":"example", "project_root":"/srv/example/", "base":"refs/remotes/origin/HEAD",
	    "harness":"claude", "models":{"sonnet":"claude-sonnet-example","haiku":"claude-haiku-example","opus":"claude-opus-5-5"},
	    "default_coders":["sonnet"], "launcher_preference":["ghostty","commands"]
	  }]}
	}`
	if err := os.WriteFile(user, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(project, []byte(`{"team":{"roots":[{"name":"project"}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings := LoadConfig(user, project)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "team.roots may be set only in the user file") {
		t.Fatalf("project team config warnings = %v", warnings)
	}
	if len(cfg.Board.TeamRoots) != 1 {
		t.Fatalf("team roots = %+v", cfg.Board.TeamRoots)
	}
	root := cfg.Board.TeamRoots[0]
	if root.Name != "example" || root.ProjectRoot != "/srv/example" || root.Models["sonnet"] != "claude-sonnet-example" {
		t.Fatalf("parsed team root = %+v", root)
	}
}

// Review finding: every amq-board call repeated the retired-page migration warning.
func TestLoadConfigMapsRetiredPages(t *testing.T) {
	// Retired IDs map in silence: projects, roadmap and history name the
	// Work page. The reader skips the removed New team page. A landing
	// view that names Work beside a pages list without it is skipped with
	// one notice and no warning, so the file is not refused. Only another
	// view with no HTML page gets one drop warning that names it as written.
	for _, test := range []struct {
		name, body, pages, landing, dropped string
		mail, notice                        bool
	}{
		{name: "main example", body: `{"pages":["home","decisions","inbox","coders","floor","projects","roadmap","history","models","sources"],"landing_view":"home","retro_mail":true}`, pages: "inbox,team,flow,cost,status", landing: "inbox", mail: true},
		{name: "owner instructions", body: `{"pages":["inbox","instructions","orders"],"landing_view":"instructions"}`, pages: "inbox,orders", landing: "orders"},
		// Review finding: a board.json the last release accepted, with the
		// Work and New team pages, gave a warning, and every owner answer
		// was refused.
		{name: "Work page and removed New team page", body: `{"pages":["newteam","inbox","flow","roadmap","orders"],"landing_view":"flow"}`, pages: "inbox,flow,orders", landing: "flow"},
		{name: "only removed pages", body: `{"pages":["newteam"],"landing_view":"newteam"}`},
		{name: "landing view projects", body: `{"pages":["inbox","orders"],"landing_view":"projects"}`, pages: "inbox,orders", notice: true},
		{name: "landing view roadmap", body: `{"pages":["inbox","orders"],"landing_view":"roadmap"}`, pages: "inbox,orders", notice: true},
		{name: "landing view history", body: `{"pages":["inbox","orders"],"landing_view":"history"}`, pages: "inbox,orders", notice: true},
		{name: "removed page beside another view with no HTML page", body: `{"pages":["newteam","next","inbox"]}`, pages: "inbox", dropped: "next"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "board.json")
			if err := os.WriteFile(path, []byte(test.body), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, warnings := LoadConfig(path, "")
			want := 0
			if test.dropped != "" {
				want = 1
			}
			if len(warnings) != want || (want == 1 && !strings.Contains(warnings[0], test.dropped+" have no HTML page; dropped")) {
				t.Fatalf("migration warnings = %v", warnings)
			}
			if strings.Join(cfg.Board.Pages, ",") != test.pages || cfg.Board.LandingView != test.landing || cfg.Board.RetroMail != test.mail {
				t.Fatalf("migrated config = %+v", cfg.Board)
			}
			if got := len(cfg.Deprecations) == 1 && strings.Contains(cfg.Deprecations[0], "landing_view names the Work page"); got != test.notice || !test.notice && len(cfg.Deprecations) != 0 {
				t.Fatalf("notices = %q, want a Work landing notice: %v", cfg.Deprecations, test.notice)
			}
		})
	}
}

// Review finding on #3193: a landing view that names Work in one file and a
// pages list without Work in the other gave a warning, which refuses every
// owner action, and dropped the pages list.
func TestLoadConfigIgnoresWorkLandingAcrossFiles(t *testing.T) {
	const pages, landing = `{"pages":["inbox","team"]}`, `{"landing_view":"projects"}`
	for _, test := range []struct{ name, user, project string }{
		{"landing in the user file", landing, pages},
		{"landing in the project file", pages, landing},
		{"landing in both files", landing, `{"pages":["inbox","team"],"landing_view":"flow"}`},
		{"user file with Work listed", `{"pages":["inbox","flow"],"landing_view":"flow"}`, pages},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			user, project := filepath.Join(dir, "user.json"), filepath.Join(dir, "project.json")
			for path, body := range map[string]string{user: test.user, project: test.project} {
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cfg, warnings := LoadConfig(user, project)
			if len(warnings) != 0 || len(cfg.Deprecations) != 1 {
				t.Fatalf("warnings = %q, notices = %q; want one notice only", warnings, cfg.Deprecations)
			}
			if got := strings.Join(cfg.Board.Pages, ","); got != "inbox,team" || cfg.Board.LandingView != "" {
				t.Fatalf("pages = %s, landing = %q", got, cfg.Board.LandingView)
			}
		})
	}
}

// A pages entry with no HTML page, such as next, is dropped with one warning
// that names the entries as the user wrote them; the rest of the selection
// still applies.
func TestLoadConfigDropsCLIOnlyPages(t *testing.T) {
	for _, test := range []struct{ name, body, pages, dropped string }{
		{"one CLI view", `{"pages":["next","orders","inbox"]}`, "orders,inbox", "next"},
		{"CLI view beside a retired ID", `{"pages":["inbox","next","coders"]}`, "inbox,team", "next"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "board.json")
			if err := os.WriteFile(path, []byte(test.body), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, warnings := LoadConfig(path, "")
			if strings.Join(cfg.Board.Pages, ",") != test.pages {
				t.Fatalf("pages = %v, want %s", cfg.Board.Pages, test.pages)
			}
			if len(warnings) != 1 || !strings.Contains(warnings[0], `key "pages": `+test.dropped+" have no HTML page; dropped") {
				t.Fatalf("warnings = %v, want one drop warning for %s", warnings, test.dropped)
			}
		})
	}
}

// The pages error counts entries in the list the user wrote, not in the list
// left after the drop.
func TestLoadConfigPagesErrorNamesTheWrittenEntry(t *testing.T) {
	for _, test := range []struct{ name, body, want string }{
		{"repeat after a dropped entry", `{"pages":["newteam","inbox","inbox"]}`, `entry 2 repeats view "inbox"`},
		{"unknown after a retired entry", `{"pages":["projects","inbox","bogus"]}`, `entry 2: `},
		{"only views with no HTML page", `{"pages":["newteam","next"]}`, `entry 1: view "next" has no HTML page`},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "board.json")
			if err := os.WriteFile(path, []byte(test.body), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, warnings := LoadConfig(path, "")
			if len(warnings) != 1 || !strings.Contains(warnings[0], `key "pages": `+test.want) || cfg.Board.Pages != nil {
				t.Fatalf("pages = %v, warnings = %v, want one refusal with %q", cfg.Board.Pages, warnings, test.want)
			}
		})
	}
}

// Page-selection review: a project page list must not invalidate or blame
// a landing view inherited from the user configuration.
func TestProjectPagesCannotOrphanUserLanding(t *testing.T) {
	dir := t.TempDir()
	userPath := filepath.Join(dir, "user.json")
	projectPath := filepath.Join(dir, "project.json")
	if err := os.WriteFile(userPath, []byte(`{"pages":["team"],"landing_view":"team"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(projectPath, []byte(`{"pages":["inbox"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings := LoadConfig(userPath, projectPath)
	if len(warnings) != 1 || !strings.Contains(warnings[0], projectPath) || !strings.Contains(warnings[0], `"pages"`) {
		t.Fatalf("project pages warning = %v", warnings)
	}
	if strings.Join(cfg.Board.Pages, ",") != "team" || cfg.Board.LandingView != "team" {
		t.Fatalf("user selection was not preserved: %+v", cfg.Board)
	}
}

// Review of PR #2034: refused project values must preserve the complete
// page selection inherited from the user file.
func TestInvalidProjectLandingKeepsUserSelection(t *testing.T) {
	for _, tc := range []struct {
		name, project string
		keys          []string
	}{
		{name: "unlisted landing", project: `{"landing_view":"team"}`, keys: []string{"landing_view"}},
		{name: "unknown landing", project: `{"landing_view":"mystery"}`, keys: []string{"landing_view"}},
		{name: "compound change", project: `{"pages":["inbox"],"landing_view":"mystery"}`, keys: []string{"pages", "landing_view"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			userPath := filepath.Join(dir, "user.json")
			projectPath := filepath.Join(dir, "project.json")
			if err := os.WriteFile(userPath, []byte(`{"pages":["orders"],"landing_view":"orders"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(projectPath, []byte(tc.project), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, warnings := LoadConfig(userPath, projectPath)
			if len(warnings) != len(tc.keys) {
				t.Fatalf("warnings = %v, want %d", warnings, len(tc.keys))
			}
			for _, key := range tc.keys {
				if !strings.Contains(strings.Join(warnings, "\n"), `"`+key+`"`) {
					t.Errorf("warnings = %v, want key %s", warnings, key)
				}
			}
			if strings.Join(cfg.Board.Pages, ",") != "orders" || cfg.Board.LandingView != "orders" {
				t.Fatalf("user selection was not preserved: %+v", cfg.Board)
			}
		})
	}
}

func TestParseDurationRejectsDayOverflow(t *testing.T) {
	if period, err := ParseDuration("106752d"); err == nil {
		t.Fatalf("one day beyond time.Duration returned %v without an error", period)
	}
	if period, err := ParseDuration("106751d"); err != nil || period <= 0 {
		t.Fatalf("largest complete day duration = %v, %v", period, err)
	}
}

func oneBadKeyChecks(key string) func(t *testing.T, cfg FileConfig, warnings []string) {
	return func(t *testing.T, cfg FileConfig, warnings []string) {
		if len(warnings) != 1 || !strings.Contains(warnings[0], `"`+key+`"`) {
			t.Fatalf("warnings = %v, want only the refused %s key", warnings, key)
		}
		if cfg.Board.LivenessWindow != 5*time.Minute {
			t.Fatalf("valid liveness_window not kept: %v", cfg.Board.LivenessWindow)
		}
		if !cfg.SourceBeads || !cfg.SourceGitHub {
			t.Fatalf("refused sources changed source config: %+v", cfg)
		}
	}
}
