package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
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
		return errors.New("expected ALIAS=MODEL")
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
	fmt.Fprintln(os.Stderr, "Usage: amq-board team roots add <path> --name NAME --harness claude|codex|pi --launcher LAUNCHER --model ALIAS=MODEL [--default-coder ALIAS] [--base REF]\n       amq-board team new [--repo NAME|PATH] [--lead [harness:]model] [--coders N] [--harness HARNESS] [--coder-model MODEL] [--consultant harness:model] [--launcher LAUNCHER] [--name NAME] [--mission TEXT] [--dry-run|--plan] [--yes --trust TRUST_TOKEN] [--action-id ID --choice ITEM=OPTION]\n       amq-board team defaults --lead [harness:]model --coders N:harness:model [--consultant harness:model] --launcher LAUNCHER\n       amq-board team defaults --reset\n       team roots add currently writes legacy schema-1 roots only; agy is not accepted")
	return exitUsage
}

func runTeamRootsAdd(args []string, stdout io.Writer) error {
	if err := ownerproof.GuardWrite(os.Getenv(sessionpin.EnvRoot), thread.HumanHandle); err != nil {
		return err
	}
	flags := flag.NewFlagSet("amq-board team roots add", flag.ContinueOnError)
	name := flags.String("name", "", "repository choice name (required)")
	harness := flags.String("harness", "", "legacy harness: claude, codex, or pi (required)")
	base := flags.String("base", "", "worktree base ref")
	var models teamRootModels
	var defaultCoders, launchers teamRootStrings
	flags.Var(&models, "model", "model choice as ALIAS=MODEL; repeatable")
	flags.Var(&defaultCoders, "default-coder", "default coder model alias; repeatable")
	flags.Var(&launchers, "launcher", "managed launcher preference; repeatable")
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: amq-board team roots add <path> --name NAME --harness claude|codex|pi --launcher LAUNCHER --model ALIAS=MODEL [--default-coder ALIAS] [--base REF]")
		fmt.Fprintln(os.Stderr, "Adds one legacy schema-1 team.roots entry to the user board.json. Agy is not accepted. Top-level keys are sorted; existing values and roots are preserved.")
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
	if *name == "" || *harness == "" {
		return exitcode.UsageError("--name and --harness are required")
	}
	// SHORTCUT: allow agy here one release after the reader that accepts agy roots ships.
	if *harness == launch.AgyProvider {
		return exitcode.UsageError("agy roots are not writable with roots add in this release")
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
	repository, err := board.ValidateTeamRepository(board.TeamRepository{
		Name: *name, ProjectRoot: projectRoot, Base: *base, Harness: *harness,
		Models: map[string]string(models), DefaultCoders: append([]string(nil), defaultCoders...), LauncherPreference: preferences,
	})
	if err != nil {
		return exitcode.UsageError("invalid team repository: %v", err)
	}
	dir, err := amqhome.EnsureDir()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, board.ConfigFile)
	migratedPages := false
	if err := lock.WithExclusiveFileLock(path+".lock", func() error {
		original, mode, err := readTeamRootsConfig(path)
		if err != nil {
			return err
		}
		candidate, err := addTeamRootJSON(original, repository, cwd)
		if err != nil {
			return err
		}
		candidate, migratedPages, err = board.MigrateRetiredPageConfigJSON(candidate)
		if err != nil {
			return err
		}
		_, oldWarnings := board.LoadConfig(path, "")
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
	_, err = fmt.Fprintf(stdout, "Added team repository %s at %s. Lead model: %s\n", repository.Name, repository.ProjectRoot, repository.LeadModel())
	return err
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

func addTeamRootJSON(original []byte, repository board.TeamRepository, cwd string) ([]byte, error) {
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
	for _, raw := range roots {
		var existing board.TeamRootFile
		if json.Unmarshal(raw, &existing) != nil {
			continue
		}
		if existing.Name == repository.Name {
			return nil, exitcode.UsageError("team repository name %q already exists", existing.Name)
		}
		if existing.ProjectRoot != "" {
			canonical, resolveErr := launch.ResolveProjectRoot(existing.ProjectRoot, cwd)
			if filepath.Clean(existing.ProjectRoot) == repository.ProjectRoot || resolveErr == nil && canonical == repository.ProjectRoot {
				return nil, exitcode.UsageError("team repository root %q already exists", repository.ProjectRoot)
			}
		}
	}
	encoded, err := json.Marshal(repository)
	if err != nil {
		return nil, err
	}
	roots = append(roots, json.RawMessage(encoded))
	team["roots"] = marshalTeamRootsArray(roots)
	document["team"] = marshalTeamRootsObject(team)
	candidate := append(marshalTeamRootsObject(document), '\n')
	if err := format.RejectDuplicateJSONKeysFold(candidate, "$"); err != nil {
		return nil, fmt.Errorf("refusing board.json with case-variant team or roots keys: %w", err)
	}
	return candidate, nil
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
