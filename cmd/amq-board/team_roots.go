package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

const teamRootsConfigMaxBytes = 4 << 20

type teamRootModels map[string]string

func (models *teamRootModels) String() string { return "" }
func (models *teamRootModels) Set(value string) error {
	alias, model, ok := strings.Cut(value, "=")
	if !ok || alias == "" || model == "" {
		return errors.New("expected ALIAS=MODEL or HARNESS:ALIAS=MODEL")
	}
	if harness, qualifiedAlias, qualified := strings.Cut(alias, ":"); qualified && (harness == "" || qualifiedAlias == "") {
		return errors.New("expected HARNESS:ALIAS=MODEL")
	}
	if *models == nil {
		*models = teamRootModels{}
	}
	if _, exists := (*models)[alias]; exists {
		return fmt.Errorf("model alias %q is repeated", alias)
	}
	(*models)[alias] = model
	return nil
}

type teamRootStrings []string

func (values *teamRootStrings) String() string { return strings.Join(*values, ",") }
func (values *teamRootStrings) Set(value string) error {
	if value == "" {
		return errors.New("value cannot be empty")
	}
	if slices.Contains(*values, value) {
		return fmt.Errorf("value %q is repeated", value)
	}
	*values = append(*values, value)
	return nil
}

func runTeam(args []string, stdin io.Reader, stdout io.Writer) int {
	if len(args) >= 1 && args[0] == "new" {
		return runTeamNew(args[1:], stdin, stdout)
	}
	if len(args) >= 1 && args[0] == "defaults" {
		if err := runTeamDefaults(args[1:], stdout); err != nil {
			fmt.Fprintln(os.Stderr, "amq-board:", err)
			return exitcode.GetExitCode(err)
		}
		return 0
	}
	if len(args) >= 2 && args[0] == "roots" && args[1] == "add" {
		if err := runTeamRootsAdd(args[2:], stdout); err != nil {
			fmt.Fprintln(os.Stderr, "amq-board:", err)
			return exitcode.GetExitCode(err)
		}
		return 0
	}
	fmt.Fprintln(os.Stderr, "Usage: amq-board team roots add <path> --name NAME --harness PROVIDER [--harness PROVIDER ...] --launcher LAUNCHER --model ALIAS=MODEL [--model HARNESS:ALIAS=MODEL ...] [--default-coder ALIAS] [--base REF]\n       amq-board team new [PATH | --repo NAME|PATH] [--lead [harness:]model] [--coders N] [--harness HARNESS] [--coder-model MODEL] [--coder harness:model ...] [--consultant harness:model] [--launcher LAUNCHER] [--name NAME] [--mission TEXT] [--dry-run|--plan] [--yes --trust TRUST_TOKEN] [--action-id ID --choice ITEM=OPTION]\n       amq-board team defaults --lead [harness:]model (--coders N:harness:model | --coder harness:model ...) [--consultant harness:model] --launcher LAUNCHER\n       amq-board team defaults --reset\n       team roots add keeps a legacy primary provider and writes additional providers to harness_models")
	return exitUsage
}

func runTeamRootsAdd(args []string, stdout io.Writer) error {
	if err := ownerproof.GuardWrite(os.Getenv(sessionpin.EnvRoot), thread.HumanHandle); err != nil {
		return err
	}
	flags := flag.NewFlagSet("amq-board team roots add", flag.ContinueOnError)
	name := flags.String("name", "", "repository choice name (required)")
	base := flags.String("base", "", "worktree base ref")
	var models teamRootModels
	var harnesses, defaultCoders, launchers teamRootStrings
	flags.Var(&harnesses, "harness", "provider: claude, codex, pi, or additional agy; repeatable")
	flags.Var(&models, "model", "model choice as ALIAS=MODEL or HARNESS:ALIAS=MODEL; repeatable")
	flags.Var(&defaultCoders, "default-coder", "default coder model alias; repeatable")
	flags.Var(&launchers, "launcher", "managed launcher preference; repeatable")
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: amq-board team roots add <path> --name NAME --harness PROVIDER [--harness PROVIDER ...] --launcher LAUNCHER --model ALIAS=MODEL [--model HARNESS:ALIAS=MODEL ...] [--default-coder ALIAS] [--base REF]")
		fmt.Fprintln(os.Stderr, "Adds a team.roots entry to the user board.json. The first provider is the legacy primary; later providers use harness_models. Repeating the same name and path merges providers and launchers. Top-level keys are sorted; existing values and roots are preserved.")
		flags.PrintDefaults()
	}
	positionals, err := parseTeamRootsArgs(flags, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return exitcode.UsageError("%v", err)
	}
	if len(positionals) != 1 {
		return exitcode.UsageError("team roots add requires exactly one repository path")
	}
	if strings.ContainsFunc(positionals[0], unicode.IsControl) {
		return exitcode.UsageError("repository path contains a control character")
	}
	if strings.TrimSpace(positionals[0]) != positionals[0] || strings.TrimSpace(positionals[0]) == "" {
		return exitcode.UsageError("repository path is blank or padded with whitespace")
	}
	if *name == "" {
		return exitcode.UsageError("--name is required")
	}
	if len(harnesses) == 0 {
		return teamRootsMissingHarness(positionals[0], *name)
	}
	if len(launchers) == 0 {
		return exitcode.UsageError("at least one managed --launcher is required")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	projectRoot, err := launch.ResolveProjectRoot(positionals[0], cwd)
	if err != nil {
		return exitcode.UsageError("%v", strings.ReplaceAll(err.Error(), "--project-root", "repository path"))
	}
	top, err := workspace.TopLevel(projectRoot)
	if err != nil {
		return fmt.Errorf("repository root is not a Git worktree: %w", err)
	}
	if filepath.Clean(top) != projectRoot {
		return exitcode.UsageError("repository path is inside Git worktree %q; pass that worktree root", top)
	}
	preferences := append([]string(nil), launchers...)
	managed := false
	for _, preference := range preferences {
		managed = managed || preference != launch.LauncherCommands
	}
	if !managed {
		return exitcode.UsageError("at least one managed --launcher is required")
	}
	if !slices.Contains(preferences, launch.LauncherCommands) {
		preferences = append(preferences, launch.LauncherCommands)
	}
	catalogs, err := teamRootCatalogs(models, harnesses)
	if err != nil {
		return exitcode.UsageError("%v", err)
	}
	primary := harnesses[0]
	var harnessModels map[string]map[string]string
	for _, harness := range harnesses[1:] {
		if harnessModels == nil {
			harnessModels = map[string]map[string]string{}
		}
		harnessModels[harness] = catalogs[harness]
	}
	repository, err := board.ValidateSchema2TeamRepository(board.TeamRepository{
		Name: *name, ProjectRoot: projectRoot, Base: *base, Harness: primary,
		Models: catalogs[primary], DefaultCoders: append([]string(nil), defaultCoders...),
		HarnessModels: harnessModels, LauncherPreference: preferences,
	})
	if err != nil {
		return exitcode.UsageError("invalid team repository: %v", err)
	}
	dir, err := amqhome.EnsureDir()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, board.ConfigFile)
	updated := false
	migratedPages := false
	if err := lock.WithExclusiveFileLock(path+".lock", func() error {
		original, mode, err := readTeamRootsConfig(path)
		if err != nil {
			return err
		}
		candidate, err := addTeamRootJSON(original, &repository, &updated, cwd)
		if err != nil {
			return err
		}
		candidate, migratedPages, err = board.MigrateRetiredPageConfigJSON(candidate)
		if err != nil {
			return err
		}
		// Compare by the migrated page IDs: a pages entry the reader already
		// dropped as projects, and drops as flow after the migration, is not
		// a new warning.
		var oldWarnings []string
		if original != nil {
			migrated, _, err := board.MigrateRetiredPageConfigJSON(original)
			if err != nil {
				return err
			}
			oldWarnings = board.ConfigWarnings(path, migrated)
		}
		validate := func(tempPath string) error {
			cfg, warnings := board.LoadConfig(tempPath, "")
			if extra := newTeamRootsWarnings(oldWarnings, warnings, tempPath, path); len(extra) != 0 {
				return fmt.Errorf("board config validation: %s", strings.Join(extra, "; "))
			}
			for _, root := range cfg.Board.TeamRoots {
				if root.Name == repository.Name && reflect.DeepEqual(root, repository) {
					return nil
				}
			}
			return errors.New("board config validation dropped the new root")
		}
		return writeTeamRootsConfig(path, original, candidate, mode, validate)
	}); err != nil {
		return err
	}
	if migratedPages {
		if _, err := fmt.Fprintf(stdout, "Updated retired page IDs in %s.\n", path); err != nil {
			return err
		}
	}
	action := "Added"
	if updated {
		action = "Updated"
	}
	_, err = fmt.Fprintf(stdout, "%s team repository %s at %s. Lead model: %s\n", action, repository.Name, repository.ProjectRoot, board.MergedNewTeamLeadModel(nil, repository))
	return err
}

func teamRootsMissingHarness(path, name string) error {
	installed := []string{}
	for _, provider := range []string{launch.ClaudeProvider, launch.CodexProvider, launch.AgyProvider, launch.PiProvider} {
		if _, err := exec.LookPath(provider); err == nil {
			installed = append(installed, provider)
		}
	}
	providers := "Installed providers: none of claude, codex, agy, pi found on PATH."
	if len(installed) != 0 {
		providers = "Installed providers: " + strings.Join(installed, ", ") + "."
	}
	example := board.Quote([]string{"amq-board", "team", "roots", "add", path, "--name", name,
		"--harness", "claude", "--model", "opus=claude-opus-5-5", "--default-coder", "opus",
		"--harness", "codex", "--model", "codex:gpt=gpt-5.5", "--launcher", "tmux"})
	return exitcode.UsageError("--harness is required. %s\nExample: %s", providers, example)
}

func teamRootCatalogs(models teamRootModels, harnesses []string) (map[string]map[string]string, error) {
	catalogs := make(map[string]map[string]string, len(harnesses))
	for _, harness := range harnesses {
		catalogs[harness] = map[string]string{}
	}
	for qualifiedAlias, model := range models {
		harness, alias := harnesses[0], qualifiedAlias
		if provider, unqualified, qualified := strings.Cut(qualifiedAlias, ":"); qualified {
			harness, alias = provider, unqualified
		}
		catalog, selected := catalogs[harness]
		if !selected {
			return nil, fmt.Errorf("model %q names provider %q without a matching --harness", qualifiedAlias, harness)
		}
		if _, exists := catalog[alias]; exists {
			return nil, fmt.Errorf("model alias %q is repeated for provider %q", alias, harness)
		}
		catalog[alias] = model
	}
	for _, harness := range harnesses {
		if len(catalogs[harness]) == 0 {
			return nil, fmt.Errorf("provider %q needs at least one --model", harness)
		}
	}
	return catalogs, nil
}

func parseTeamRootsArgs(flags *flag.FlagSet, args []string) ([]string, error) {
	var positionals []string
	for len(args) != 0 {
		if err := flags.Parse(args); err != nil {
			return nil, err
		}
		remaining := flags.Args()
		if len(remaining) == 0 {
			break
		}
		positionals = append(positionals, remaining[0])
		args = remaining[1:]
	}
	return positionals, nil
}

func readTeamRootsConfig(path string) ([]byte, os.FileMode, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0o600, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, 0, errors.New("board.json is a symlink; edit its target file by hand")
	}
	if !info.Mode().IsRegular() {
		return nil, 0, errors.New("board.json is not a regular file")
	}
	data, err := fsq.ReadRegularNoFollowBounded(path, teamRootsConfigMaxBytes)
	return data, info.Mode().Perm(), err
}

func addTeamRootJSON(original []byte, repository *board.TeamRepository, changed *bool, cwd string) ([]byte, error) {
	if original == nil {
		original = []byte("{}")
	}
	if err := format.RejectDuplicateJSONKeysFold(original, "$"); err != nil {
		return nil, fmt.Errorf("invalid board.json: %w", err)
	}
	document, err := teamRootsObject(original)
	if err != nil {
		return nil, err
	}
	team := map[string]json.RawMessage{}
	if raw, exists := document["team"]; exists {
		team, err = teamRootsObject(raw)
		if err != nil {
			return nil, errors.New("board.json team must be an object")
		}
	}
	var roots []json.RawMessage
	if raw, exists := team["roots"]; exists {
		if err := json.Unmarshal(raw, &roots); err != nil || roots == nil {
			return nil, errors.New("board.json team.roots must be an array")
		}
	}
	mergedExisting := false
	var conflict error
	for index, raw := range roots {
		var existing board.TeamRootFile
		if json.Unmarshal(raw, &existing) != nil {
			continue
		}
		sameName := existing.Name == repository.Name
		sameRoot := false
		if existing.ProjectRoot != "" {
			canonical, resolveErr := launch.ResolveProjectRoot(existing.ProjectRoot, cwd)
			sameRoot = filepath.Clean(existing.ProjectRoot) == repository.ProjectRoot || resolveErr == nil && canonical == repository.ProjectRoot
		}
		if sameName && sameRoot {
			if existing.HarnessModelsUnreadable() {
				return nil, fmt.Errorf("team roots entry %q field harness_models cannot be decoded; fix or remove harness_models for this entry in board.json, then retry", existing.Name)
			}
			if err := validateTeamRootUpdate(existing.TeamRepository, *repository); err != nil {
				return nil, err
			}
			merged := existing.TeamRepository
			board.MergeNewTeamRepository(&merged, *repository)
			validated, validateErr := board.ValidateTeamRepository(merged)
			if validateErr != nil {
				return nil, exitcode.UsageError("invalid merged team repository: %v", validateErr)
			}
			updated, updateErr := mergeTeamRootJSON(raw, validated)
			if updateErr != nil {
				return nil, updateErr
			}
			roots[index], *repository, mergedExisting, *changed = updated, validated, true, true
			break
		}
		if conflict == nil && sameName {
			conflict = exitcode.UsageError("team repository name %q already exists", existing.Name)
		}
		if conflict == nil && sameRoot {
			conflict = exitcode.UsageError("team repository root %q already exists", repository.ProjectRoot)
		}
	}
	if !mergedExisting && conflict != nil {
		return nil, conflict
	}
	if !mergedExisting {
		if repository.Harness == launch.AgyProvider {
			return nil, exitcode.UsageError("agy roots are not writable as a legacy primary provider")
		}
		encoded, err := json.Marshal(repository)
		if err != nil {
			return nil, err
		}
		roots = append(roots, json.RawMessage(encoded))
	}
	team["roots"] = marshalTeamRootsArray(roots)
	document["team"] = marshalTeamRootsObject(team)
	candidate := append(marshalTeamRootsObject(document), '\n')
	if err := format.RejectDuplicateJSONKeysFold(candidate, "$"); err != nil {
		return nil, fmt.Errorf("refusing board.json with case-variant team or roots keys: %w", err)
	}
	return candidate, nil
}

func validateTeamRootUpdate(existing, update board.TeamRepository) error {
	if update.Base != "" && update.Base != existing.Base {
		return exitcode.UsageError("cannot change --base from %q to %q", existing.Base, update.Base)
	}
	if len(update.DefaultCoders) != 0 && !slices.Equal(update.DefaultCoders, existing.DefaultCoders) {
		return exitcode.UsageError("cannot change --default-coder from %v to %v", existing.DefaultCoders, update.DefaultCoders)
	}
	checkCatalog := func(harness string, catalog map[string]string) error {
		existingCatalog := existing.HarnessModels[harness]
		if harness == existing.Harness {
			existingCatalog = existing.Models
		}
		for alias, model := range catalog {
			if current, found := existingCatalog[alias]; found && current != model {
				return exitcode.UsageError("team repository provider %q model alias %q already maps to %q, not %q", harness, alias, current, model)
			}
		}
		return nil
	}
	if err := checkCatalog(update.Harness, update.Models); err != nil {
		return err
	}
	for harness, catalog := range update.HarnessModels {
		if err := checkCatalog(harness, catalog); err != nil {
			return err
		}
	}
	return nil
}

func mergeTeamRootJSON(original json.RawMessage, repository board.TeamRepository) (json.RawMessage, error) {
	fields, err := teamRootsObject(original)
	if err != nil {
		return nil, errors.New("board.json team root must be an object")
	}
	encoded, err := json.Marshal(repository)
	if err != nil {
		return nil, err
	}
	updated := map[string]json.RawMessage{}
	if err := json.Unmarshal(encoded, &updated); err != nil {
		return nil, err
	}
	for key, value := range updated {
		fields[key] = value
	}
	return marshalTeamRootsObject(fields), nil
}

func teamRootsObject(data []byte) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("JSON value must be an object")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return nil, errors.New("JSON value must be an object")
	}
	return fields, nil
}

func marshalTeamRootsObject(fields map[string]json.RawMessage) []byte {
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

func marshalTeamRootsArray(values []json.RawMessage) []byte {
	out := []byte{'['}
	for i, value := range values {
		if i != 0 {
			out = append(out, ',')
		}
		out = append(out, value...)
	}
	return append(out, ']')
}

func newTeamRootsWarnings(before, after []string, tempPath, configPath string) []string {
	counts := map[string]int{}
	for _, warning := range before {
		counts[warning]++
	}
	var extra []string
	for _, warning := range after {
		warning = strings.ReplaceAll(warning, tempPath, configPath)
		if counts[warning] != 0 {
			counts[warning]--
			continue
		}
		extra = append(extra, warning)
	}
	return extra
}

// SHORTCUT: the digest CAS narrows the editor race, but an editor save after
// the check can still be lost. A shared editor lock is the upgrade path.
func writeTeamRootsConfig(path string, original, candidate []byte, mode os.FileMode, validate func(string) error) error {
	_, err := fsq.WriteFileAtomicFollowLinksChecked(filepath.Dir(path), filepath.Base(path), candidate, mode, func(tempPath string) error {
		if validate != nil {
			if err := validate(tempPath); err != nil {
				return err
			}
		}
		current, err := fsq.ReadRegularNoFollowBounded(path, teamRootsConfigMaxBytes)
		if original == nil {
			if !errors.Is(err, os.ErrNotExist) {
				return errors.New("board.json changed while preparing; retry")
			}
			return nil
		}
		if err != nil || !bytes.Equal(current, original) {
			return errors.New("board.json changed while preparing; retry")
		}
		return nil
	})
	return err
}
