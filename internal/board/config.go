package board

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// ConfigFile is the board configuration's name, under ~/.amq for the user
// file and under <project>/.amq for project overrides.
const ConfigFile = boardcontract.ConfigFileName

const displayTitleLimit = 80

// Provider is an external provider the owner registered in the user file.
// Only the user file may define its executable and arguments.
type Provider struct {
	Name    string
	Exec    string
	Args    []string
	TTL     time.Duration
	Enabled bool
}

// FileConfig is the merged user and project configuration.
type FileConfig struct {
	Board                 Config
	BeadsAssignees        []string
	GitHubLogins          []string
	GitHubIdentities      map[string]string // login -> AMQ handle
	SourceBeads           bool
	SourceGitHub          bool
	GitHubRepos           []string // owner/repo
	GitHubTTL             time.Duration
	FollowOwnItemsIn      string // project whose watch follows the account's own outside items; empty is off
	FollowOwnItemsPrivate bool   // explicit opt-in to include private/internal outside repositories; off by default
	TokenOnce             bool
	ReadyToMergeWaitsH    bool
	Providers             []Provider
	// Usage is the "usage" key of the user file, loaded with the rest so
	// that serve keeps it with the last good configuration.
	Usage usage.Settings

	// RejectedKeys lists top-level keys whose values or required entries were
	// rejected. Warnings remain human-readable; callers use this for authority.
	RejectedKeys []string `json:"-"`
	ReadFailed   bool     `json:"-"`

	// Deprecations is non-fatal configuration noise a reader of this file
	// wants logged once and does not want treated as a refused edit. The
	// caller logs each one once with the configuration-load stream and
	// applies the rest of the configuration as told. A retired section
	// (suggestions, classify, on-demand request labels) goes here; a hard
	// validation error stays in the warnings return from LoadConfig.
	Deprecations []string `json:"-"`
}

// DefaultFileConfig is the configuration with no file.
func DefaultFileConfig() FileConfig {
	return FileConfig{
		Board:              DefaultConfig(),
		GitHubIdentities:   map[string]string{},
		SourceBeads:        true,
		SourceGitHub:       true,
		GitHubTTL:          10 * time.Minute,
		TokenOnce:          true,
		ReadyToMergeWaitsH: true,
	}
}

type rawConfig struct {
	Pages       *[]string `json:"pages"`
	LandingView *string   `json:"landing_view"`
	Title       *string   `json:"title"`
	// Suggestions is retired: only key presence is observed, never the
	// value shape, so an unparseable retired section cannot refuse the rest.
	HasSuggestions bool
	HasOpen        bool
	OpenProblem    string
	Humans         *struct {
		BeadsAssignees []string `json:"beads_assignees"`
		GitHubLogins   []string `json:"github_logins"`
	} `json:"humans"`
	Identities *struct {
		GitHub map[string]string `json:"github"`
	} `json:"identities"`
	LivenessWindow        *string           `json:"liveness_window"`
	StaleAfter            *string           `json:"stale_after"`
	ReadyGrace            *string           `json:"ready_grace"`
	ShippedWindow         *string           `json:"shipped_window"`
	DialogWait            *string           `json:"dialog_wait"`
	AnswerHold            *string           `json:"answer_hold"`
	DailyDigest           *string           `json:"daily_digest"`
	OwnerQuestionReminder *string           `json:"owner_question_reminder"`
	ObligationMaxAge      *string           `json:"obligation_max_age"`
	RetroMail             *bool             `json:"retro_mail"`
	DecidedWindow         *string           `json:"decided_window"`
	OwnerAudit            *rawOwnerAudit    `json:"owner_audit"`
	Notifications         *rawNotifications `json:"notifications"`
	Open                  *rawOpen          `json:"open"`
	Sources               *struct {
		Beads  *bool `json:"beads"`
		GitHub *bool `json:"github"`
	} `json:"sources"`
	Forges *struct {
		GitHub *rawGitHub `json:"github"`
	} `json:"forges"`
	Providers []rawProvider `json:"providers"`
	Team      *rawTeam      `json:"team"`

	RejectedKeys []string
	ReadFailed   bool
	ReadError    error
}

type rawOwnerAudit struct {
	Enabled     bool `json:"enabled"`
	MaxFindings *int `json:"max_findings"`
}

type rawNotifications struct {
	Popup *string `json:"popup"`
}

type rawOpen struct {
	Enabled *bool `json:"enabled"`
}

func (o *rawOpen) UnmarshalJSON(data []byte) error {
	type value rawOpen
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode((*value)(o))
}

// openJSONProblem finds duplicate and case-variant keys that encoding/json
// would otherwise accept or overwrite. Scope 0 is the file, scope 1 is open.
func openJSONProblem(data []byte) string {
	decoder := json.NewDecoder(bytes.NewReader(data))
	problem := ""
	set := func(text string) {
		if problem == "" {
			problem = text
		}
	}
	var walk func(int)
	walk = func(scope int) {
		token, err := decoder.Token()
		if err != nil {
			return
		}
		delimiter, ok := token.(json.Delim)
		if !ok {
			return
		}
		switch delimiter {
		case '{':
			seen := map[string]bool{}
			for decoder.More() {
				token, err = decoder.Token()
				if err != nil {
					return
				}
				key, ok := token.(string)
				if !ok {
					return
				}
				if scope == 0 {
					if key == "open" && seen[key] {
						set("duplicate \"open\" key")
					}
					if key != "open" && strings.EqualFold(key, "open") {
						set(fmt.Sprintf("key %q must be \"open\"", key))
					}
				}
				if scope == 1 {
					if key == "enabled" && seen[key] {
						set("duplicate \"enabled\" key in \"open\"")
					}
					if key != "enabled" && strings.EqualFold(key, "enabled") {
						set(fmt.Sprintf("key %q in \"open\" must be \"enabled\"", key))
					}
				}
				seen[key] = true
				next := -1
				if scope == 0 && key == "open" {
					next = 1
				}
				walk(next)
			}
			_, _ = decoder.Token()
		case '[':
			for decoder.More() {
				walk(-1)
			}
			_, _ = decoder.Token()
		}
	}
	walk(0)
	return problem
}

type rawGitHub struct {
	ReviewRoutes             map[string]string `json:"review_routes"`
	Repos                    []string          `json:"repos"`
	TTL                      *string           `json:"ttl"`
	TokenOnce                *bool             `json:"token_once"`
	FollowOwnItemsIn         *string           `json:"follow_own_items_in"`
	FollowOwnItemsPrivate    *bool             `json:"follow_own_items_private"`
	ReadyToMergeWaitsOnHuman *bool             `json:"ready_to_merge_waits_on_human"`
}

type rawTeam struct {
	Roots []TeamRootFile `json:"roots"`
}

type rawProvider struct {
	Name    string   `json:"name"`
	Exec    *string  `json:"exec"`
	Args    []string `json:"args"`
	TTL     *string  `json:"ttl"`
	Enabled *bool    `json:"enabled"`
}

var providerNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// LoadConfig reads the user file and then a distinct project file. A missing file
// is not an error. The project file may set only display and scope keys and
// enable or disable providers the user file registers; anything else in it
// is refused with one warning line and dropped. An unreadable or invalid
// file is reported as a warning and leaves other defaults in place. A refused
// user file also switches board auto-start off.
func LoadConfig(userPath, projectPath string) (FileConfig, []string) {
	cfg := DefaultFileConfig()
	var warnings []string
	warn := func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }

	if raw, ok := readRawConfig(userPath, warn); ok {
		applyUser(&cfg, raw, userPath, warn)
		cfg.RejectedKeys = append(cfg.RejectedKeys, raw.RejectedKeys...)
	} else {
		cfg.ReadFailed = raw.ReadFailed
		if raw.ReadFailed {
			cfg.Board.Open.Enabled = false
			warn("%s: %v; board auto-start is off; fix the user file", userPath, raw.ReadError)
		}
	}
	userInfo, userStatErr := os.Stat(userPath)
	projectInfo, projectStatErr := os.Stat(projectPath)
	if userStatErr == nil && projectStatErr == nil && os.SameFile(userInfo, projectInfo) {
		return cfg, warnings
	}
	if raw, ok := readRawConfig(projectPath, warn); ok {
		applyProject(&cfg, raw, projectPath, warn)
		cfg.RejectedKeys = append(cfg.RejectedKeys, raw.RejectedKeys...)
	} else {
		cfg.ReadFailed = cfg.ReadFailed || raw.ReadFailed
		if raw.ReadFailed {
			warn("%s: %v; using defaults", projectPath, raw.ReadError)
		}
	}
	return cfg, warnings
}

func readRawConfig(path string, warn func(string, ...any)) (rawConfig, bool) {
	var raw rawConfig
	if path == "" {
		return raw, false
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return raw, false
	}
	if err != nil {
		raw.ReadFailed = true
		raw.ReadError = err
		return raw, false
	}
	return decodeRawConfig(path, data, warn)
}

// ConfigWarnings returns the warnings LoadConfig(path, "") gives when the
// file at path holds data.
func ConfigWarnings(path string, data []byte) []string {
	var warnings []string
	warn := func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }
	if raw, ok := decodeRawConfig(path, data, warn); ok {
		cfg := DefaultFileConfig()
		applyUser(&cfg, raw, path, warn)
	} else if raw.ReadFailed {
		warn("%s: %v; board auto-start is off; fix the user file", path, raw.ReadError)
	}
	return warnings
}

func decodeRawConfig(path string, data []byte, warn func(string, ...any)) (rawConfig, bool) {
	var raw rawConfig
	// Decode the file as one object per key, then re-decode each known key
	// into its expected type so one malformed key does not discard every
	// valid one. An unknown key is ignored exactly as the typed decoder
	// always ignored it; an invalid file or a non-object body still falls
	// back to defaults.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		raw.ReadFailed = true
		raw.ReadError = err
		return raw, false
	}
	raw.OpenProblem = openJSONProblem(data)
	// The pages list stays as written: applyShared maps it, so a warning or
	// an error names the user's own entries.
	migrateRetiredLandingField(fields)
	decode := func(key string, dst any) {
		rawValue, present := fields[key]
		if !present {
			return
		}
		// A failed decode may modify its destination. Assign the field only
		// after the entire value, including nested members, has parsed.
		candidate := reflect.New(reflect.TypeOf(dst).Elem())
		if err := json.Unmarshal(rawValue, candidate.Interface()); err != nil {
			if key != "open" {
				warn("%s: key %q: %v; this key ignored, the rest apply", path, key, err)
			}
			raw.RejectedKeys = append(raw.RejectedKeys, key)
			return
		}
		reflect.ValueOf(dst).Elem().Set(candidate.Elem())
	}
	if _, present := fields["suggestions"]; present {
		raw.HasSuggestions = true
	}
	if _, present := fields["open"]; present {
		raw.HasOpen = true
	}
	// The struct tags are the only list of file keys. A newly tagged field
	// cannot silently fall out of this decoder list.
	reflectType := reflect.TypeOf(raw)
	reflectValue := reflect.ValueOf(&raw).Elem()
	for i := range reflectType.NumField() {
		key := strings.Split(reflectType.Field(i).Tag.Get("json"), ",")[0]
		if key == "" || key == "-" {
			continue
		}
		decode(key, reflectValue.Field(i).Addr().Interface())
	}
	return raw, true
}

func applyUser(cfg *FileConfig, raw rawConfig, path string, warn func(string, ...any)) {
	if raw.Title != nil {
		title := strings.TrimSpace(*raw.Title)
		if title == "" || !utf8.ValidString(title) || utf8.RuneCountInString(title) > displayTitleLimit || strings.ContainsFunc(title, unicode.IsControl) || hasDisplayControl(title) {
			warn("%s: key %q: title must be 1-%d characters with no control or formatting characters; this key ignored", path, "title", displayTitleLimit)
		} else {
			cfg.Board.DisplayTitle = title
		}
	}
	if raw.HasSuggestions {
		cfg.Deprecations = append(cfg.Deprecations, path+": suggestions were removed in this release; the section is ignored")
	}
	if h := raw.Humans; h != nil {
		cfg.BeadsAssignees = append([]string(nil), h.BeadsAssignees...)
		cfg.GitHubLogins = append([]string(nil), h.GitHubLogins...)
	}
	if id := raw.Identities; id != nil {
		for login, handle := range id.GitHub {
			if !validHandle(handle) {
				warn("%s: identities.github[%q]: invalid handle %q; ignored", path, login, handle)
				continue
			}
			cfg.GitHubIdentities[strings.ToLower(login)] = handle
		}
	}
	if raw.Notifications != nil && raw.Notifications.Popup != nil {
		switch *raw.Notifications.Popup {
		case "off", NotificationPopupBlocking:
			cfg.Board.Notifications.Popup = *raw.Notifications.Popup
		default:
			warn("%s: notifications.popup %q is not \"off\" or \"blocking\"; ignored", path, *raw.Notifications.Popup)
		}
	}
	if raw.OpenProblem != "" {
		cfg.Board.Open.Enabled = false
		warn("%s: %s; board auto-start is off; fix the user file", path, raw.OpenProblem)
	} else if raw.HasOpen {
		if raw.Open == nil || raw.Open.Enabled == nil {
			cfg.Board.Open.Enabled = false
			warn("%s: open must be an object with only a boolean \"enabled\" key; board auto-start is off; fix the user file", path)
		} else {
			cfg.Board.Open.Enabled = *raw.Open.Enabled
		}
	}
	if audit := raw.OwnerAudit; audit != nil {
		maxFindings := 5
		if audit.MaxFindings != nil {
			maxFindings = *audit.MaxFindings
		}
		if maxFindings < 1 || maxFindings > 10 {
			warn("%s: owner_audit.max_findings must be between 1 and 10; owner_audit ignored", path)
		} else {
			cfg.Board.OwnerAudit = OwnerAuditSettings{Enabled: audit.Enabled, MaxFindings: maxFindings}
		}
	}
	applyShared(cfg, raw, path, warn)
	if raw.Team != nil {
		cfg.Board.TeamRoots = nil
		seen := map[string]bool{}
		for _, rawRoot := range raw.Team.Roots {
			repository := rawRoot.TeamRepository
			catalog := repository.HarnessModels
			repository.HarnessModels = nil
			root, err := ValidateSchema2TeamRepository(repository)
			if err != nil {
				warn("%s: team.roots entry %q: %v; ignored", path, rawRoot.Name, err)
				cfg.RejectedKeys = append(cfg.RejectedKeys, "team")
				continue
			}
			if rawRoot.catalogInvalid {
				warn("%s: team.roots entry %q: harness_models is invalid; ignored", path, rawRoot.Name)
			} else if err := validateTeamHarnessModels(catalog); err != nil {
				warn("%s: team.roots entry %q: %v; ignored", path, rawRoot.Name, err)
			} else {
				root.HarnessModels = catalog
			}
			if seen[root.Name] {
				warn("%s: team.roots entry %q is listed twice; the first entry wins", path, root.Name)
				continue
			}
			seen[root.Name] = true
			cfg.Board.TeamRoots = append(cfg.Board.TeamRoots, root)
		}
	}
	if g := githubOf(raw); g != nil && g.ReviewRoutes != nil {
		cfg.Board.ReviewRoutes = make(map[string]string)
		for repo, route := range g.ReviewRoutes {
			session, handle, ok := strings.Cut(route, "/")
			if !boardcontract.IsRepoSlug(repo) || repo != strings.ToLower(repo) || !ok || fsq.ValidateHandle(session) != nil || fsq.ValidateHandle(handle) != nil || handle == "user" {
				warn("%s: invalid forges.github.review_routes entry %q: expected lowercase owner/repo and session/reviewer", path, repo)
				continue
			}
			cfg.Board.ReviewRoutes[repo] = route
		}
	}
	if g := githubOf(raw); g != nil && g.TokenOnce != nil {
		cfg.TokenOnce = *g.TokenOnce
	}
	if g := githubOf(raw); g != nil && g.FollowOwnItemsIn != nil {
		if dir := *g.FollowOwnItemsIn; dir == "" || filepath.IsAbs(dir) {
			cfg.FollowOwnItemsIn = dir
		} else {
			warn("%s: forges.github.follow_own_items_in %q is not an absolute project path; ignored", path, dir)
			cfg.RejectedKeys = append(cfg.RejectedKeys, "follow_own_items_in")
		}
	}
	if g := githubOf(raw); g != nil && g.FollowOwnItemsPrivate != nil {
		cfg.FollowOwnItemsPrivate = *g.FollowOwnItemsPrivate
	}
	if g := githubOf(raw); g != nil && g.TTL != nil {
		if d, err := ParseDuration(*g.TTL); err == nil && d > 0 {
			cfg.GitHubTTL = d
		} else {
			warn("%s: forges.github.ttl %q is not a duration; ignored", path, *g.TTL)
		}
	}
	seen := map[string]bool{}
	for _, p := range raw.Providers {
		switch {
		case !providerNameRe.MatchString(p.Name):
			warn("%s: provider name %q is invalid; ignored", path, p.Name)
			continue
		case seen[p.Name]:
			warn("%s: provider %q is listed twice; the first entry wins", path, p.Name)
			continue
		case p.Exec == nil || !filepath.IsAbs(*p.Exec):
			warn("%s: provider %q needs an absolute exec path; ignored", path, p.Name)
			continue
		}
		seen[p.Name] = true
		prov := Provider{Name: p.Name, Exec: *p.Exec, Args: append([]string(nil), p.Args...), TTL: 10 * time.Minute, Enabled: true}
		if p.TTL != nil {
			if d, err := ParseDuration(*p.TTL); err == nil {
				prov.TTL = max(d, time.Minute)
			} else {
				warn("%s: provider %q ttl %q is not a duration; using 10m", path, p.Name, *p.TTL)
			}
		}
		if p.Enabled != nil {
			prov.Enabled = *p.Enabled
		}
		cfg.Providers = append(cfg.Providers, prov)
	}
}

func applyProject(cfg *FileConfig, raw rawConfig, path string, warn func(string, ...any)) {
	if raw.Title != nil {
		warn("%s: title may be set only in the user file; ignored", path)
	}
	if raw.OwnerAudit != nil {
		warn("%s: owner_audit may be set only in the user file; ignored", path)
	}
	if raw.Notifications != nil {
		warn("%s: notifications may be set only in the user file; ignored", path)
	}
	if raw.HasOpen {
		warn("%s: open may be set only in the user file; ignored", path)
	}
	if raw.HasSuggestions {
		cfg.Deprecations = append(cfg.Deprecations, path+": suggestions were removed in this release; the section is ignored")
	}
	if raw.Humans != nil {
		warn("%s: humans may be set only in the user file; ignored", path)
	}
	if raw.Identities != nil {
		warn("%s: identities may be set only in the user file; ignored", path)
	}
	if raw.Team != nil {
		warn("%s: team.roots may be set only in the user file; ignored", path)
	}
	if g := githubOf(raw); g != nil {
		if g.ReviewRoutes != nil {
			warn("%s: forges.github.review_routes may be set only in the user file; ignored", path)
		}
		if g.TokenOnce != nil {
			warn("%s: forges.github.token_once may be set only in the user file; ignored", path)
		}
		if g.FollowOwnItemsIn != nil {
			warn("%s: forges.github.follow_own_items_in may be set only in the user file; ignored", path)
		}
		if g.FollowOwnItemsPrivate != nil {
			warn("%s: forges.github.follow_own_items_private may be set only in the user file; ignored", path)
		}
		if g.TTL != nil {
			warn("%s: forges.github.ttl may be set only in the user file; ignored", path)
		}
	}
	applyShared(cfg, raw, path, warn)
	for _, p := range raw.Providers {
		if p.Exec != nil || p.Args != nil || p.TTL != nil {
			warn("%s: provider %q: exec, args, and ttl may be set only in the user file; refused", path, p.Name)
			continue
		}
		i := providerIndex(cfg.Providers, p.Name)
		if i < 0 {
			warn("%s: provider %q is not registered in the user file; refused", path, p.Name)
			continue
		}
		if p.Enabled != nil {
			cfg.Providers[i].Enabled = *p.Enabled
		}
	}
}

// applyShared applies the keys both files may set.
func applyShared(cfg *FileConfig, raw rawConfig, path string, warn func(string, ...any)) {
	var droppedPages []string
	if raw.Pages != nil && validatePages(*raw.Pages) == nil {
		var pages []string
		pages, droppedPages = pageSelection(*raw.Pages)
		raw.Pages = &pages
		if len(pages) == 0 {
			// The list names only removed pages: it selects nothing now.
			raw.Pages = nil
		}
	}
	if raw.LandingView != nil && removedPage(*raw.LandingView) {
		raw.LandingView = nil
	}
	landingFitsPages := false
	if raw.Pages != nil && raw.LandingView != nil {
		landingFitsPages = validateLandingView(*raw.Pages, *raw.LandingView) == nil
	}
	ignoreWorkLanding := func() {
		notice := path + `: landing_view names the Work page, and pages does not list it; landing_view is ignored. Add "flow" to pages to show Work`
		if !slices.Contains(cfg.Deprecations, notice) {
			cfg.Deprecations = append(cfg.Deprecations, notice)
		}
	}
	if raw.Pages != nil {
		err := validatePages(*raw.Pages)
		if err == nil && workLandingOutsidePages(*raw.Pages, cfg.Board.LandingView) {
			// The other file named Work as its landing view.
			ignoreWorkLanding()
			cfg.Board.LandingView = ""
		}
		if err == nil && (raw.LandingView == nil || !landingFitsPages) && cfg.Board.LandingView != "" && !slices.Contains(*raw.Pages, cfg.Board.LandingView) {
			err = fmt.Errorf("does not include landing_view %q", cfg.Board.LandingView)
		}
		if err != nil {
			warn("%s: key %q: %v; this key ignored", path, "pages", err)
		} else {
			if len(droppedPages) > 0 {
				warn("%s: key %q: %s have no HTML page; dropped", path, "pages", strings.Join(droppedPages, ", "))
			}
			cfg.Board.Pages = append([]string(nil), (*raw.Pages)...)
		}
	}
	if raw.LandingView != nil && workLandingOutsidePages(cfg.Board.Pages, *raw.LandingView) {
		ignoreWorkLanding()
		raw.LandingView = nil
	}
	if raw.LandingView != nil {
		if err := validateLandingView(cfg.Board.Pages, *raw.LandingView); err != nil {
			warn("%s: key %q: %v; this key ignored", path, "landing_view", err)
		} else {
			cfg.Board.LandingView = *raw.LandingView
		}
	}
	setDuration := func(name string, v *string, dst *time.Duration) {
		if v == nil {
			return
		}
		d, err := ParseDuration(*v)
		if err != nil || d <= 0 {
			warn("%s: %s %q is not a positive duration; ignored", path, name, *v)
			return
		}
		*dst = d
	}
	setDuration("liveness_window", raw.LivenessWindow, &cfg.Board.LivenessWindow)
	setDuration("stale_after", raw.StaleAfter, &cfg.Board.StaleAfter)
	setDuration("ready_grace", raw.ReadyGrace, &cfg.Board.ReadyGrace)
	setDuration("shipped_window", raw.ShippedWindow, &cfg.Board.ShippedWindow)
	setDuration("dialog_wait", raw.DialogWait, &cfg.Board.DialogWait)
	if v := raw.DailyDigest; v != nil {
		if *v == "" {
			cfg.Board.DailyDigest = ""
		} else if _, err := time.Parse("15:04", *v); err != nil {
			warn("%s: daily_digest %q is not a host-local HH:MM time; ignored", path, *v)
		} else {
			cfg.Board.DailyDigest = *v
		}
	}
	if v := raw.OwnerQuestionReminder; v != nil {
		if d, err := ParseDuration(*v); err != nil || d < 0 {
			warn("%s: owner_question_reminder %q is not a non-negative duration; ignored", path, *v)
		} else {
			cfg.Board.OwnerQuestionReminder = d
		}
	}
	if v := raw.AnswerHold; v != nil {
		if d, err := ParseDuration(*v); err != nil || d < 0 || d > 10*time.Minute {
			warn("%s: answer_hold %q is not a duration from 0s to 10m; ignored", path, *v)
		} else {
			cfg.Board.AnswerHold = d
		}
	}
	if v := raw.ObligationMaxAge; v != nil {
		if _, err := ParseDuration(*v); err != nil {
			cfg.RejectedKeys = append(cfg.RejectedKeys, "obligation_max_age")
			warn("%s: obligation_max_age %q is not a duration; ignored", path, *v)
		} else {
			cfg.Board.ObligationMaxAge = *v
		}
	}
	if raw.RetroMail != nil {
		cfg.Board.RetroMail = *raw.RetroMail
	}
	if v := raw.DecidedWindow; v != nil {
		if d, err := ParseDuration(*v); err != nil || d < time.Minute {
			warn("%s: decided_window %q is not a duration of one minute or more; ignored", path, *v)
		} else {
			cfg.Board.DecidedWindow = d
		}
	}
	if s := raw.Sources; s != nil {
		if s.Beads != nil {
			cfg.SourceBeads = *s.Beads
		}
		if s.GitHub != nil {
			cfg.SourceGitHub = *s.GitHub
		}
	}
	if g := githubOf(raw); g != nil {
		if g.Repos != nil {
			cfg.GitHubRepos = nil
			for _, r := range g.Repos {
				if !boardcontract.IsRepoSlug(r) {
					warn("%s: forges.github.repos entry %q is not owner/repo; ignored", path, r)
					cfg.RejectedKeys = append(cfg.RejectedKeys, "forges")
					continue
				}
				cfg.GitHubRepos = append(cfg.GitHubRepos, r)
			}
		}
		if g.ReadyToMergeWaitsOnHuman != nil {
			cfg.ReadyToMergeWaitsH = *g.ReadyToMergeWaitsOnHuman
		}
	}
}

// removedPages had an HTML page before the one page layout. A board.json
// from then may name one in pages or landing_view: the reader skips it
// without a warning, because that file was valid when it was written.
var removedPages = map[string]bool{"newteam": true}

// workLandingOutsidePages reports a landing_view that names the Work page
// when the pages list in force leaves Work out. A release without the Work
// page accepted that file, so the reader skips the key and says so in one
// notice: a warning would refuse every owner action on that file.
func workLandingOutsidePages(pages []string, landing string) bool {
	view, _ := migrateRetiredPage(landing)
	return view == "flow" && len(pages) > 0 && !slices.Contains(pages, "flow")
}

// removedPage reports whether a page name a board.json may hold, retired IDs
// included, names a removed page.
func removedPage(id string) bool {
	view, _ := migrateRetiredPage(id)
	return removedPages[view]
}

var retiredPageViewIDs = map[string]string{
	"home": "inbox", "decisions": "inbox", "requests": "inbox",
	"coders": "team", "floor": "team",
	"projects": "flow", "roadmap": "flow", "history": "flow",
	"instructions": "orders", "models": "cost", "sources": "status",
}

// MigrateRetiredPageConfigJSON replaces retired page IDs in a raw board
// configuration. Unknown fields and values that the reader would refuse stay
// unchanged. The caller owns validation and the atomic write.
func MigrateRetiredPageConfigJSON(data []byte) ([]byte, bool, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return nil, false, errors.New("board config must be a JSON object")
	}
	if !migrateRetiredPageFields(fields) {
		return data, false, nil
	}
	return append(marshalRawConfigObject(fields), '\n'), true, nil
}

func marshalRawConfigObject(fields map[string]json.RawMessage) []byte {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	out := []byte{'{'}
	for i, key := range keys {
		if i != 0 {
			out = append(out, ',')
		}
		encoded, _ := json.Marshal(key)
		out = append(out, encoded...)
		out = append(out, ':')
		out = append(out, fields[key]...)
	}
	return append(out, '}')
}

// migrateRetiredPageFields maps retired IDs only: a pages entry with no HTML
// page stays in the owner's file, and the reader skips or drops it. A
// pages list the reader refuses, such as one that repeats a view, stays as
// written, so the migration never turns a refused list into an accepted one.
func migrateRetiredPageFields(fields map[string]json.RawMessage) bool {
	changed := false
	if value, ok := fields["pages"]; ok {
		var pages []string
		if err := json.Unmarshal(value, &pages); err == nil && pages != nil && validatePages(pages) == nil {
			var migrated bool
			pages, migrated = migrateRetiredPages(pages)
			if migrated {
				encoded, _ := json.Marshal(pages)
				fields["pages"] = encoded
				changed = true
			}
		}
	}
	return migrateRetiredLandingField(fields) || changed
}

func migrateRetiredLandingField(fields map[string]json.RawMessage) bool {
	value, ok := fields["landing_view"]
	if !ok {
		return false
	}
	var landing string
	if err := json.Unmarshal(value, &landing); err != nil {
		return false
	}
	landing, migrated := migrateRetiredPage(landing)
	if !migrated {
		return false
	}
	encoded, _ := json.Marshal(landing)
	fields["landing_view"] = encoded
	return true
}

func migrateRetiredPage(id string) (string, bool) {
	mapped, ok := retiredPageViewIDs[id]
	if !ok {
		return id, false
	}
	return mapped, true
}

func migrateRetiredPages(pages []string) ([]string, bool) {
	mapped := append([]string(nil), pages...)
	changed := false
	for index, id := range mapped {
		var retired bool
		mapped[index], retired = migrateRetiredPage(id)
		changed = changed || retired
	}
	if !changed {
		return mapped, false
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(mapped))
	for _, id := range mapped {
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out, true
}

// pageSelection turns a valid pages list, as the user wrote it, into the HTML
// page set. A retired ID becomes its current view, and a view that several
// retired IDs name appears once. A removed page is skipped. Another view with
// no HTML page is dropped and returned as the user wrote it.
func pageSelection(written []string) (pages, dropped []string) {
	seen := map[string]bool{}
	for _, id := range written {
		if removedPage(id) {
			continue
		}
		view, _ := migrateRetiredPage(id)
		if v, _ := boardViews.lookup(view); v.nav == cliOnly {
			dropped = append(dropped, id)
			continue
		}
		if !seen[view] {
			seen[view] = true
			pages = append(pages, view)
		}
	}
	return pages, dropped
}

// validatePages checks a pages list as the user wrote it, so an error names
// the user's own entry. A retired ID counts as its current view. Views with no
// HTML page are dropped later; a list with no HTML page is refused and names
// its first such entry. A removed page is not counted there.
func validatePages(pages []string) error {
	if len(pages) == 0 {
		return errors.New("must name at least one view")
	}
	seen := map[string]bool{}
	hasPage, noPage := false, -1
	for i, id := range pages {
		if seen[id] {
			return fmt.Errorf("entry %d repeats view %q", i, id)
		}
		seen[id] = true
		view, _ := migrateRetiredPage(id)
		v, err := boardViews.lookup(view)
		if err != nil {
			return fmt.Errorf("entry %d: %w", i, err)
		}
		switch {
		case v.nav != cliOnly:
			hasPage = true
		case !removedPage(id) && noPage < 0:
			noPage = i
		}
	}
	if !hasPage && noPage >= 0 {
		return fmt.Errorf("entry %d: view %q has no HTML page", noPage, pages[noPage])
	}
	return nil
}

func validateLandingView(pages []string, id string) error {
	v, err := boardViews.lookup(id)
	if err != nil {
		return err
	}
	if v.nav == cliOnly {
		return fmt.Errorf("view %q has no HTML page", id)
	}
	if len(pages) > 0 && !slices.Contains(pages, id) {
		return fmt.Errorf("view %q is not listed in pages", id)
	}
	return nil
}

func githubOf(raw rawConfig) *rawGitHub {
	if raw.Forges == nil {
		return nil
	}
	return raw.Forges.GitHub
}

func providerIndex(ps []Provider, name string) int {
	for i, p := range ps {
		if p.Name == name {
			return i
		}
	}
	return -1
}

// ParseDuration accepts the board file's Go-duration or whole-day forms.
func ParseDuration(raw string) (time.Duration, error) {
	return boardcontract.ParseDuration(raw)
}

// NormalizeRepos lowercases, validates, and sorts a repo set, dropping
// duplicates.
func NormalizeRepos(repos []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range repos {
		r = strings.ToLower(r)
		if boardcontract.IsRepoSlug(r) && !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	sort.Strings(out)
	return out
}
