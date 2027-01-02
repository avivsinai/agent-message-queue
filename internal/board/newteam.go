package board

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const (
	TeamCreateMaxFollowers   = 6
	newTeamMissionCharacters = 4000
	newTeamNameMaxBytes      = 40
	newTeamClaudeModelID     = "claude-opus-5-5"
)

var (
	newTeamAliasPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	newTeamModelPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
	newTeamNamePattern    = fmt.Sprintf(`^[a-z0-9](?:[a-z0-9\-]{0,%d}[a-z0-9])?$`, newTeamNameMaxBytes-2)
	newTeamNameExpression = regexp.MustCompile(newTeamNamePattern)
	newTeamReservedNames  = makeNewTeamReservedNames()
)

func makeNewTeamReservedNames() map[string]string {
	baseNames := fsq.BaseOwnsDirNames()
	names := make(map[string]string, len(baseNames)+1)
	for _, name := range append(baseNames, "collab") {
		names[name] = newTeamReservedNameError(name)
	}
	return names
}

func newTeamReservedNameError(name string) string {
	return fmt.Sprintf("team name %q is reserved", name)
}

// NormalizeTeamName derives the default name from a repository alias and
// applies the same validation as an explicitly supplied team name.
func NormalizeTeamName(repositoryName string) (string, error) {
	name := TeamNameText(repositoryName)
	if name == "" {
		return "", fmt.Errorf("cannot derive a team name from repository %q", repositoryName)
	}
	if err := ValidateTeamName(name); err != nil {
		return "", err
	}
	return name, nil
}

// TeamNameText is the text of NormalizeTeamName without its checks: it can be
// empty or a reserved name. Each run of characters outside [a-z0-9] after
// lowercasing becomes one dash, edge dashes are trimmed, and the text has at
// most 40 bytes.
func TeamNameText(text string) string {
	var normalized strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(text) {
		valid := teamNameRune(r) && r != '-'
		if !valid {
			if normalized.Len() == 0 || lastDash {
				continue
			}
			normalized.WriteByte('-')
			lastDash = true
			continue
		}
		normalized.WriteRune(r)
		lastDash = false
	}
	name := strings.Trim(normalized.String(), "-")
	if len(name) > newTeamNameMaxBytes {
		name = strings.Trim(name[:newTeamNameMaxBytes], "-")
	}
	return name
}

// ValidateTeamName checks a normalized team name and identifies reserved aliases.
func ValidateTeamName(name string) error {
	if !newTeamNameExpression.MatchString(name) {
		return fmt.Errorf("invalid team name %q", name)
	}
	if message, reserved := newTeamReservedNames[name]; reserved {
		return errors.New(message)
	}
	return nil
}

func teamNameRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-'
}

// TeamRepository is trusted user-file configuration. ProjectRoot is resolved
// by the server. Creation selects this trusted repository by name.
type TeamRepository struct {
	Name               string                       `json:"name"`
	ProjectRoot        string                       `json:"project_root"`
	Base               string                       `json:"base,omitempty"`
	Harness            string                       `json:"harness"`
	Models             map[string]string            `json:"models"`
	DefaultCoders      []string                     `json:"default_coders,omitempty"`
	HarnessModels      map[string]map[string]string `json:"harness_models,omitempty"`
	LauncherPreference []string                     `json:"launcher_preference,omitempty"`
}

// TeamRootFile is the lenient board.json projection. TeamRepository itself
// stays strict inside saved plans; only this file-facing type tolerates a bad
// new catalog without dropping an otherwise valid legacy root.
type TeamRootFile struct {
	TeamRepository
	catalogInvalid bool
}

func (r *TeamRootFile) UnmarshalJSON(data []byte) error {
	var wire struct {
		Name               string            `json:"name"`
		ProjectRoot        string            `json:"project_root"`
		Base               string            `json:"base,omitempty"`
		Harness            string            `json:"harness"`
		Models             map[string]string `json:"models"`
		DefaultCoders      []string          `json:"default_coders,omitempty"`
		HarnessModels      json.RawMessage   `json:"harness_models,omitempty"`
		LauncherPreference []string          `json:"launcher_preference,omitempty"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	r.TeamRepository = TeamRepository{Name: wire.Name, ProjectRoot: wire.ProjectRoot, Base: wire.Base, Harness: wire.Harness,
		Models: wire.Models, DefaultCoders: wire.DefaultCoders, LauncherPreference: wire.LauncherPreference}
	r.catalogInvalid = false
	if len(wire.HarnessModels) != 0 {
		var catalogs map[string]map[string]string
		if err := json.Unmarshal(wire.HarnessModels, &catalogs); err != nil {
			r.catalogInvalid = true
		} else {
			r.HarnessModels = catalogs
		}
	}
	return nil
}

// HarnessModelsUnreadable reports a provider map that could not be decoded.
// Writers must refuse to replace the root rather than discard that map.
func (r TeamRootFile) HarnessModelsUnreadable() bool {
	return r.catalogInvalid
}

// LeadModel returns the same model to the page and to the server-built launch.
// The sorted aliases preserve deterministic defaults for non-Claude providers.
func (r TeamRepository) LeadModel() string {
	if r.Harness == launch.ClaudeProvider {
		return newTeamClaudeModelID
	}
	return r.firstModel()
}

func (r TeamRepository) firstModel() string {
	aliases := slices.Sorted(maps.Keys(r.Models))
	if len(aliases) == 0 {
		return ""
	}
	return r.Models[aliases[0]]
}

type TeamCoordinator struct {
	Session string `json:"session"`
	Handle  string `json:"handle"`
}

// NewTeamView is the shared projection. A repository is a configured choice,
// not evidence that its provider or launcher is available.
type NewTeamView struct {
	Coordinator       *TeamCoordinator    `json:"coordinator,omitempty"`
	CoordinatorCount  int                 `json:"coordinator_count"`
	Available         bool                `json:"available"`
	Reason            string              `json:"reason,omitempty"`
	MaxCoders         int                 `json:"max_coders"`
	MissionCharacters int                 `json:"mission_max_characters"`
	NameBytes         int                 `json:"name_max_bytes"`
	NamePattern       string              `json:"name_pattern"`
	ReservedNames     map[string]string   `json:"reserved_names"`
	Repositories      []newTeamRepository `json:"repositories"`
	SeatTypes         []string            `json:"seat_types"`
}

// newTeamRepository is a public choice. Repository paths and launch
// preferences are intentionally not embedded in HTML, text, or view JSON.
type newTeamRepository struct {
	Name          string           `json:"name"`
	Harness       string           `json:"harness"`
	Base          string           `json:"base,omitempty"`
	LeadModel     string           `json:"lead_model"`
	DefaultCoders []string         `json:"default_coders"`
	Aliases       []string         `json:"aliases"`
	Reason        string           `json:"reason,omitempty"`
	Launchers     []string         `json:"launchers"`
	Harnesses     []newTeamHarness `json:"harnesses"`
}

type newTeamHarness struct {
	Harness string         `json:"harness"`
	Models  []newTeamModel `json:"models"`
}

type newTeamModel struct {
	Alias string `json:"alias"`
	ID    string `json:"id"`
}

// ValidateTeamRepository applies the legacy team.roots configuration contract.
func ValidateTeamRepository(raw TeamRepository) (TeamRepository, error) {
	return validateTeamRepository(raw, false, true)
}

// ValidateSchema2TeamRepository applies the per-seat reader contract. Agy is
// valid here only; legacy configuration writes and schema-1 creation reject it.
func ValidateSchema2TeamRepository(raw TeamRepository) (TeamRepository, error) {
	return validateTeamRepository(raw, true, true)
}

// ValidateSavedTeamRepository checks a projected plan repository. Planning
// removes unused aliases, so a valid saved plan can have no root-harness models.
func ValidateSavedTeamRepository(raw TeamRepository, schemaVersion int) (TeamRepository, error) {
	if schemaVersion != 1 && schemaVersion != 2 {
		return raw, fmt.Errorf("team request schema is not supported")
	}
	return validateTeamRepository(raw, schemaVersion == 2, false)
}

func validateTeamRepository(raw TeamRepository, allowAgy, requireModels bool) (TeamRepository, error) {
	root := raw
	root.ProjectRoot = filepath.Clean(raw.ProjectRoot)
	if !newTeamAliasPattern.MatchString(raw.Name) {
		return root, fmt.Errorf("repository name is invalid")
	}
	if !filepath.IsAbs(root.ProjectRoot) || !newTeamModelPath(raw.ProjectRoot) {
		return root, fmt.Errorf("project_root must be absolute")
	}
	harnesses := []string{launch.ClaudeProvider, launch.CodexProvider, launch.PiProvider}
	if allowAgy {
		harnesses = append(harnesses, launch.AgyProvider)
	}
	if !slices.Contains(harnesses, raw.Harness) {
		return root, fmt.Errorf("harness %q is not supported", raw.Harness)
	}
	if requireModels && len(raw.Models) == 0 {
		return root, fmt.Errorf("models are empty")
	}
	root.Models = make(map[string]string, len(raw.Models))
	for alias, model := range raw.Models {
		if !newTeamAliasPattern.MatchString(alias) || !newTeamModelPattern.MatchString(model) {
			return root, fmt.Errorf("model alias or full model id is invalid")
		}
		root.Models[alias] = model
	}
	if len(raw.DefaultCoders) > TeamCreateMaxFollowers {
		return root, fmt.Errorf("default_coders exceeds %d coders", TeamCreateMaxFollowers)
	}
	root.DefaultCoders = slices.Clone(raw.DefaultCoders)
	for _, alias := range raw.DefaultCoders {
		if _, ok := root.Models[alias]; !ok {
			return root, fmt.Errorf("default coder model %q is not configured", alias)
		}
	}
	if err := validateTeamHarnessModels(raw.HarnessModels); err != nil {
		return root, err
	}
	if raw.HarnessModels != nil {
		root.HarnessModels = make(map[string]map[string]string, len(raw.HarnessModels))
		for harness, catalog := range raw.HarnessModels {
			root.HarnessModels[harness] = make(map[string]string, len(catalog))
			for alias, model := range catalog {
				root.HarnessModels[harness][alias] = model
			}
		}
	}
	root.LauncherPreference = slices.Clone(raw.LauncherPreference)
	if len(root.LauncherPreference) > 0 {
		cfg := launch.LocalConfig{Schema: launch.LocalConfigSchema, LauncherPreference: slices.Clone(root.LauncherPreference)}
		if err := cfg.Validate(); err != nil {
			return root, fmt.Errorf("launcher_preference: %w", err)
		}
	}
	if raw.Base != "" && (strings.TrimSpace(raw.Base) != raw.Base || !newTeamModelPattern.MatchString(raw.Base)) {
		return root, fmt.Errorf("base is not a safe ref expression")
	}
	return root, nil
}

func validateTeamHarnessModels(catalogs map[string]map[string]string) error {
	for harness, catalog := range catalogs {
		if !slices.Contains([]string{launch.ClaudeProvider, launch.CodexProvider, launch.PiProvider, launch.AgyProvider}, harness) {
			return fmt.Errorf("harness_models harness %q is not supported", harness)
		}
		for alias, model := range catalog {
			if !newTeamAliasPattern.MatchString(alias) || !newTeamModelPattern.MatchString(model) {
				return fmt.Errorf("harness_models model alias or full model id is invalid")
			}
		}
	}
	return nil
}

func newTeamModelPath(path string) bool {
	return path != "" && !strings.ContainsRune(path, '\x00')
}

// TeamCoordinatorFromRoster selects coordinator seats exactly as the Team seat
// projection does, without inventing a route from a handle.
func TeamCoordinatorFromRoster(roster []RosterSession) (TeamCoordinator, int) {
	coordinators := teamCoordinators(roster)
	if len(coordinators) == 0 {
		return TeamCoordinator{}, 0
	}
	return coordinators[len(coordinators)-1], len(coordinators)
}

func teamCoordinators(roster []RosterSession) []TeamCoordinator {
	var coordinators []TeamCoordinator
	for _, group := range roster {
		for _, seat := range append(append([]RosterAgent{}, group.Agents...), group.Quiet...) {
			if seat.Human || seat.Role != "coordinator" {
				continue
			}
			coordinators = append(coordinators, TeamCoordinator{Session: seat.Session, Handle: seat.Handle})
		}
	}
	return coordinators
}

// manyCoordinatorsError names every published coordinator and the steps that
// remove an old one. The roster does not say which one is old, so the owner
// selects the session.
func manyCoordinatorsError(coordinators []TeamCoordinator) error {
	names := make([]string, 0, len(coordinators))
	for _, coordinator := range coordinators {
		names = append(names, clean(sessionLabel(coordinator.Session)+"/"+coordinator.Handle))
	}
	slices.Sort(names)
	return fmt.Errorf("%d coordinators are published: %s; keep one: when every seat of the old session has exited, run in the hub folder, in an owner terminal: amq launch close --session <old session> --stop, then amq session remove <old session>, then amq-board sync",
		len(names), strings.Join(names, ", "))
}

// Routed reports whether a lead brief carries an upward relay command to c.
func (c TeamCoordinator) Routed() bool {
	return c.Handle != "" && c.Session != ""
}

// CoordinatorLine names the upward relay route that a lead brief carries.
func CoordinatorLine(coordinator TeamCoordinator) string {
	if !coordinator.Routed() {
		return "No coordinator is published; the lead brief has no upward relay command."
	}
	return fmt.Sprintf("Coordinator: %s in session %s; qualifying direct owner messages are relayed upward.", clean(coordinator.Handle), clean(coordinator.Session))
}

// PublishedCoordinator reads the same fresh roster as New Team. Zero
// coordinators remains valid for New Team; callers inferring a route require
// exactly one. No role or route is read from queue configuration.
func PublishedCoordinator(state Snapshot, cfg Config, now time.Time, version string, fresh Freshness) (TeamCoordinator, int, error) {
	healthy := map[string]bool{}
	for _, source := range state.Input.Results {
		healthy[source.Name] = source.Result.Status == StatusOK && !source.Result.ReadFailed
	}
	if !healthy["amq"] || !healthy["amq-history"] {
		return TeamCoordinator{}, 0, errors.New("published AMQ sources are unavailable or degraded")
	}
	if err := CheckFreshnessAt(state, cfg, now, fresh); err != nil {
		return TeamCoordinator{}, 0, errors.New("update first: the published view is stale; run amq-board sync, then try again")
	}
	roster := state.ProjectFresh(cfg, now, version, fresh).Roster
	coordinator, count := TeamCoordinatorFromRoster(roster)
	if count > 1 {
		return TeamCoordinator{}, 0, manyCoordinatorsError(teamCoordinators(roster))
	}
	if count == 1 && (coordinator.Session == "" || fsq.ValidateHandle(coordinator.Handle) != nil || fsq.ValidateHandle(coordinator.Session) != nil) {
		return TeamCoordinator{}, 0, errors.New("the published coordinator route is missing, ambiguous, or invalid")
	}
	return coordinator, count, nil
}

func newTeamFormLeadModel(repository TeamRepository) string {
	model := repository.LeadModel()
	for _, configured := range repository.Models {
		if configured == model {
			return model
		}
	}
	return ""
}

// MergedNewTeamRepository resolves an older root name to its full merged choice.
func MergedNewTeamRepository(configured []TeamRepository, name string) (TeamRepository, bool) {
	merged, choices := mergeNewTeamRepositories(configured)
	for i, repository := range configured {
		if repository.Name == name {
			return merged[choices[i]], true
		}
	}
	return TeamRepository{}, false
}

// MergedNewTeamLeadModel preserves the original choice's lead precedence.
func MergedNewTeamLeadModel(configured []TeamRepository, merged TeamRepository) string {
	repositories, choices := mergeNewTeamRepositories(configured)
	for i, choice := range repositories {
		if choice.Name == merged.Name && newTeamProjectRootKey(choice.ProjectRoot) == newTeamProjectRootKey(merged.ProjectRoot) {
			for j, candidate := range choices {
				if candidate == i {
					if model := newTeamFormLeadModel(configured[j]); model != "" {
						return model
					}
					break
				}
			}
			break
		}
	}
	if len(merged.Models) == 0 {
		return merged.LeadModel()
	}
	if model := newTeamFormLeadModel(merged); model != "" {
		return model
	}
	return merged.firstModel()
}

// MergeNewTeamRepositories combines roots that name the same folder. The
// first root keeps its public identity and primary defaults; later roots add
// their provider catalogs and managed launchers without mutating config.
func MergeNewTeamRepositories(repositories []TeamRepository) []TeamRepository {
	merged, _ := mergeNewTeamRepositories(repositories)
	return merged
}

// mergeNewTeamRepositories also maps every configured root to its public
// choice. Conflicting roots stay separate, including repeated paths and names.
func mergeNewTeamRepositories(repositories []TeamRepository) ([]TeamRepository, []int) {
	byPath := make(map[string][]int, len(repositories))
	merged := make([]TeamRepository, 0, len(repositories))
	choices := make([]int, len(repositories))
	for i, repository := range repositories {
		key := newTeamProjectRootKey(repository.ProjectRoot)
		choice := -1
		for _, candidate := range byPath[key] {
			if newTeamRepositoriesCanMerge(merged[candidate], repository) {
				choice = candidate
				break
			}
		}
		if choice >= 0 {
			MergeNewTeamRepository(&merged[choice], repository)
		} else {
			choice = len(merged)
			byPath[key] = append(byPath[key], choice)
			merged = append(merged, cloneNewTeamRepository(repository))
		}
		choices[i] = choice
	}
	return merged, choices
}

func newTeamRepositoriesCanMerge(first, second TeamRepository) bool {
	if first.Base != second.Base {
		return false
	}
	catalogs := func(repository TeamRepository) map[string]map[string]string {
		result := make(map[string]map[string]string, len(repository.HarnessModels)+1)
		for harness, catalog := range repository.HarnessModels {
			result[harness] = catalog
		}
		primary := make(map[string]string, len(repository.Models))
		for alias, model := range repository.Models {
			primary[alias] = model
		}
		for alias, model := range result[repository.Harness] {
			if _, found := primary[alias]; !found {
				primary[alias] = model
			}
		}
		result[repository.Harness] = primary
		return result
	}
	firstCatalogs, secondCatalogs := catalogs(first), catalogs(second)
	for harness, catalog := range secondCatalogs {
		for alias, model := range catalog {
			if existing, found := firstCatalogs[harness][alias]; found && existing != model {
				return false
			}
		}
	}
	return true
}

func newTeamProjectRootKey(projectRoot string) string {
	clean := filepath.Clean(projectRoot)
	canonical, err := launch.ResolveProjectRoot(clean, "/")
	if err != nil {
		return clean
	}
	return filepath.Clean(canonical)
}

func cloneNewTeamRepository(repository TeamRepository) TeamRepository {
	clone := repository
	clone.Models = maps.Clone(repository.Models)
	clone.DefaultCoders = slices.Clone(repository.DefaultCoders)
	clone.LauncherPreference = slices.Clone(repository.LauncherPreference)
	if repository.HarnessModels != nil {
		clone.HarnessModels = make(map[string]map[string]string, len(repository.HarnessModels))
		for harness, catalog := range repository.HarnessModels {
			clone.HarnessModels[harness] = maps.Clone(catalog)
		}
	}
	return clone
}

// MergeNewTeamRepository adds one root's providers and launchers to its pair.
// Callers validate compatibility before combining two configured roots.
func MergeNewTeamRepository(destination *TeamRepository, source TeamRepository) {
	mergeNewTeamProviderCatalog(destination, source.Harness, source.Models)
	for harness, catalog := range source.HarnessModels {
		mergeNewTeamProviderCatalog(destination, harness, catalog)
	}
	for _, launcher := range source.LauncherPreference {
		if slices.Contains(destination.LauncherPreference, launcher) {
			continue
		}
		if index := slices.Index(destination.LauncherPreference, launch.LauncherCommands); index >= 0 && launcher != launch.LauncherCommands {
			destination.LauncherPreference = slices.Insert(destination.LauncherPreference, index, launcher)
		} else {
			destination.LauncherPreference = append(destination.LauncherPreference, launcher)
		}
	}
}

func mergeNewTeamProviderCatalog(repository *TeamRepository, harness string, catalog map[string]string) {
	if harness == repository.Harness {
		repository.Models = mergeNewTeamModels(repository.Models, catalog)
		return
	}
	if len(catalog) == 0 {
		return
	}
	if repository.HarnessModels == nil {
		repository.HarnessModels = map[string]map[string]string{}
	}
	repository.HarnessModels[harness] = mergeNewTeamModels(repository.HarnessModels[harness], catalog)
}

func mergeNewTeamModels(destination, source map[string]string) map[string]string {
	if len(source) == 0 {
		return destination
	}
	if destination == nil {
		destination = make(map[string]string, len(source))
	}
	for alias, model := range source {
		if _, exists := destination[alias]; !exists {
			destination[alias] = model
		}
	}
	return destination
}

func newTeamRepositories(repositories []TeamRepository) []newTeamRepository {
	original := repositories
	repositories, choices := mergeNewTeamRepositories(repositories)
	leads := make([]TeamRepository, len(repositories))
	leadSet := make([]bool, len(repositories))
	aliases := make([][]string, len(repositories))
	for i, choice := range choices {
		aliases[choice] = append(aliases[choice], original[i].Name)
		if !leadSet[choice] {
			leads[choice] = original[i]
			leadSet[choice] = true
		}
	}
	rows := make([]newTeamRepository, 0, len(repositories))
	for i, repository := range repositories {
		leadRepository := repository
		if leadSet[i] {
			leadRepository = leads[i]
		}
		leadModel := newTeamFormLeadModel(leadRepository)
		if leadModel == "" {
			leadModel = newTeamFormLeadModel(repository)
		}
		row := newTeamRepository{Name: repository.Name, Harness: repository.Harness, Base: repository.Base,
			LeadModel: leadModel, DefaultCoders: append([]string{}, repository.DefaultCoders...), Aliases: aliases[i],
			Launchers: []string{}, Harnesses: []newTeamHarness{}}
		for _, launcher := range repository.LauncherPreference {
			if launcher != launch.LauncherCommands {
				row.Launchers = append(row.Launchers, launcher)
			}
		}
		harnesses := []string{repository.Harness}
		for harness := range repository.HarnessModels {
			if harness != repository.Harness {
				harnesses = append(harnesses, harness)
			}
		}
		slices.Sort(harnesses)
		if len(row.Launchers) == 0 {
			row.Reason = "No managed launcher is configured for this repository."
		}
		for _, harness := range harnesses {
			catalog := repository.HarnessModels[harness]
			if harness == repository.Harness {
				catalog = repository.Models
			}
			aliases := make([]string, 0, len(catalog))
			for alias := range catalog {
				aliases = append(aliases, alias)
			}
			slices.Sort(aliases)
			models := make([]newTeamModel, 0, len(aliases))
			for _, alias := range aliases {
				models = append(models, newTeamModel{Alias: alias, ID: catalog[alias]})
			}
			row.Harnesses = append(row.Harnesses, newTeamHarness{Harness: harness, Models: models})
		}
		rows = append(rows, row)
	}
	return rows
}

func newTeam(repositories []TeamRepository, roster []RosterSession) NewTeamView {
	view := NewTeamView{
		Available: len(repositories) > 0, MaxCoders: TeamCreateMaxFollowers,
		MissionCharacters: newTeamMissionCharacters, NameBytes: newTeamNameMaxBytes,
		NamePattern: newTeamNamePattern, ReservedNames: maps.Clone(newTeamReservedNames),
		Repositories: newTeamRepositories(repositories), SeatTypes: []string{"lead", "coder"},
	}
	if coordinator, count := TeamCoordinatorFromRoster(roster); count == 1 && coordinator.Session != "" {
		view.Coordinator, view.CoordinatorCount = &coordinator, 1
	} else if count == 1 {
		view.Available = false
		view.Reason = "The published coordinator has no named session. Use a coordinator in a named hub session for the relay."
		view.CoordinatorCount = count
	} else if count > 1 {
		view.Available = false
		view.Reason = "More than one coordinator is published. Resolve the coordinator role before starting a team."
		view.CoordinatorCount = count
	}
	if len(repositories) == 0 {
		view.Reason = "No repositories are configured. Run amq team new /absolute/path/to/repo in the hub folder; it needs no team.roots entry."
	}
	return view
}

func newTeamFields(m Model) map[string]any {
	return map[string]any{"newteam": newTeam(m.Config.TeamRoots, m.Roster)}
}

func writeNewTeam(b *strings.Builder, m Model) {
	b.WriteString("\n== New team ==\n")
	view := newTeam(m.Config.TeamRoots, m.Roster)
	if !view.Available {
		b.WriteString(view.Reason + "\n")
		return
	}
	fmt.Fprintf(b, "Team name: 1-%d lowercase letters, digits, or internal hyphens.\n", view.NameBytes)
	fmt.Fprintf(b, "Mission: required, up to %d characters. Coders: at most %d.\n", view.MissionCharacters, view.MaxCoders)
	for _, repo := range view.Repositories {
		fmt.Fprintf(b, "Repository %s · harness %s", repo.Name, repo.Harness)
		if repo.LeadModel == "" {
			b.WriteString(" · lead model: choose one")
		} else {
			fmt.Fprintf(b, " · lead model %s", repo.LeadModel)
		}
		if repo.Base != "" {
			fmt.Fprintf(b, " · base %s", repo.Base)
		}
		b.WriteByte('\n')
		if len(repo.Launchers) == 0 {
			fmt.Fprintf(b, "  Launchers: %s\n", repo.Reason)
		} else {
			fmt.Fprintf(b, "  Launchers: %s.\n", strings.Join(repo.Launchers, ", "))
		}
		for _, harness := range repo.Harnesses {
			fmt.Fprintf(b, "  %s models:\n", harness.Harness)
			for _, model := range harness.Models {
				fmt.Fprintf(b, "    %s: %s\n", model.Alias, model.ID)
			}
		}
		if len(repo.DefaultCoders) == 0 {
			b.WriteString("  Default coders: not recorded.\n")
		} else {
			fmt.Fprintf(b, "  Default coders: %s.\n", strings.Join(repo.DefaultCoders, ", "))
		}
	}
	var coordinator TeamCoordinator
	if view.Coordinator != nil {
		coordinator = *view.Coordinator
	}
	b.WriteString(CoordinatorLine(coordinator) + "\n")
	b.WriteString("amq team new <path> in the hub folder previews the team, then starts it. Worktrees are per coder.\n")
}
