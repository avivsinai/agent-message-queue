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
	"strconv"
	"strings"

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
)

const teamDefaultsMaxBytes = 64 << 10

type teamDefaults struct {
	Seats    []board.TeamCreateSeat `json:"seats"`
	Launcher string                 `json:"launcher"`
}

func teamDefaultsPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", errors.New("team defaults need a home directory")
	}
	return filepath.Join(amqhome.Under(home), "team-defaults.json"), nil
}

func parseTeamHarnessModel(value, defaultHarness string) (string, string, error) {
	harness, model, found := strings.Cut(value, ":")
	if !found {
		harness, model = defaultHarness, value
	}
	if harness == "" || model == "" {
		return "", "", errors.New("expected [harness:]full-model-id")
	}
	return harness, model, nil
}

func parseTeamDefaultCoders(value string) ([]board.TeamCreateSeat, error) {
	countText, rest, found := strings.Cut(value, ":")
	harness, model, modelFound := strings.Cut(rest, ":")
	count, err := strconv.Atoi(countText)
	if !found || !modelFound || err != nil || count < 0 || count > 6 || harness == "" || model == "" {
		return nil, errors.New("expected N:harness:full-model-id with N from 0 to 6")
	}
	seats := make([]board.TeamCreateSeat, 0, count)
	for range count {
		seats = append(seats, board.TeamCreateSeat{Type: "coder", Harness: harness, Model: model})
	}
	return seats, nil
}

func validateTeamDefaults(defaults teamDefaults) error {
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: "defaults", Repository: "defaults", Mission: "Validate defaults.",
		Seats: defaults.Seats, Launcher: defaults.Launcher}
	raw, err := json.Marshal(request)
	if err != nil {
		return err
	}
	_, err = board.DecodeTeamCreatePayload(string(raw))
	return err
}

func readTeamDefaults(path string) (teamDefaults, bool, error) {
	original, _, found, err := readTeamDefaultsRaw(path)
	if err != nil || !found {
		return teamDefaults{}, found, err
	}
	var document map[string]json.RawMessage
	if err := format.RejectDuplicateJSONKeysFold(original, "$"); err != nil {
		return teamDefaults{}, true, fmt.Errorf("invalid team defaults: %w", err)
	}
	if err := json.Unmarshal(original, &document); err != nil || document == nil {
		return teamDefaults{}, true, errors.New("team defaults must be a JSON object")
	}
	requestDocument := map[string]json.RawMessage{
		"schema_version": json.RawMessage("2"), "name": json.RawMessage(`"defaults"`),
		"repository": json.RawMessage(`"defaults"`), "mission": json.RawMessage(`"Validate defaults."`),
		"seats": document["seats"], "launcher": document["launcher"],
	}
	requestJSON, err := json.Marshal(requestDocument)
	if err != nil {
		return teamDefaults{}, true, err
	}
	request, err := board.DecodeTeamCreatePayload(string(requestJSON))
	if err != nil {
		return teamDefaults{}, true, fmt.Errorf("invalid team defaults: %w", err)
	}
	return teamDefaults{Seats: request.Seats, Launcher: request.Launcher}, true, nil
}

func readTeamDefaultsRaw(path string) ([]byte, os.FileMode, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0o600, false, nil
	}
	if err != nil {
		return nil, 0, true, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, 0, true, errors.New("team-defaults.json must not be a symlink")
	}
	if !info.Mode().IsRegular() {
		return nil, 0, true, errors.New("team-defaults.json must be a regular file")
	}
	if info.Mode().Perm() != 0o600 {
		return nil, 0, true, fmt.Errorf("team-defaults.json mode is %04o, want 0600", info.Mode().Perm())
	}
	if fsq.LinkCount(info) != 1 {
		return nil, 0, true, errors.New("team-defaults.json must have exactly one link")
	}
	data, err := fsq.ReadRegularNoFollowBounded(path, teamDefaultsMaxBytes)
	return data, info.Mode().Perm(), true, err
}

func writeTeamDefaults(path string, defaults teamDefaults) error {
	if err := validateTeamDefaults(defaults); err != nil {
		return exitcode.UsageError("invalid team defaults: %v", err)
	}
	return lock.WithExclusiveFileLock(path+".lock", func() error {
		original, mode, found, err := readTeamDefaultsRaw(path)
		if err != nil {
			return err
		}
		if !found {
			original = []byte("{}")
		}
		if err := format.RejectDuplicateJSONKeysFold(original, "$"); err != nil {
			return fmt.Errorf("invalid team defaults: %w", err)
		}
		var document map[string]json.RawMessage
		if err := json.Unmarshal(original, &document); err != nil || document == nil {
			return errors.New("team defaults must be a JSON object")
		}
		seats, _ := json.Marshal(defaults.Seats)
		launcher, _ := json.Marshal(defaults.Launcher)
		document["seats"], document["launcher"] = seats, launcher
		candidate := append(marshalTeamRootsObject(document), '\n')
		_, err = fsq.WriteFileAtomicFollowLinksChecked(filepath.Dir(path), filepath.Base(path), candidate, mode, func(tempPath string) error {
			if _, _, err := readTeamDefaults(tempPath); err != nil {
				return err
			}
			current, _, currentFound, err := readTeamDefaultsRaw(path)
			if err != nil {
				return err
			}
			if !found {
				if currentFound {
					return errors.New("team-defaults.json changed while preparing; retry")
				}
				return nil
			}
			if !currentFound || !bytes.Equal(current, original) {
				return errors.New("team-defaults.json changed while preparing; retry")
			}
			return nil
		})
		return err
	})
}

func runTeamDefaults(args []string, stdout io.Writer) error {
	if err := ownerproof.GuardWrite(os.Getenv(sessionpin.EnvRoot), thread.HumanHandle); err != nil {
		return err
	}
	flags := flag.NewFlagSet("amq-board team defaults", flag.ContinueOnError)
	lead := flags.String("lead", "", "lead as [harness:]full-model-id")
	coders := flags.String("coders", "", "coders as N:harness:full-model-id")
	launcher := flags.String("launcher", "", "managed launcher")
	reset := flags.Bool("reset", false, "remove team defaults")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return exitcode.UsageError("%v", err)
	}
	if flags.NArg() != 0 {
		return exitcode.UsageError("team defaults accepts no positional arguments")
	}
	path, err := teamDefaultsPath()
	if err != nil {
		return err
	}
	if *reset {
		if *lead != "" || *coders != "" || *launcher != "" {
			return exitcode.UsageError("--reset cannot be combined with defaults")
		}
		if _, err := os.Stat(filepath.Dir(path)); errors.Is(err, os.ErrNotExist) {
			_, err = fmt.Fprintln(stdout, "Team defaults removed.")
			return err
		}
		if err := lock.WithExclusiveFileLock(path+".lock", func() error {
			if _, _, found, err := readTeamDefaultsRaw(path); err != nil {
				return err
			} else if !found {
				return nil
			}
			return os.Remove(path)
		}); err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, "Team defaults removed.")
		return err
	}
	if *lead == "" || *coders == "" || *launcher == "" {
		return exitcode.UsageError("--lead, --coders, and --launcher are required; use --reset alone to remove defaults")
	}
	leadHarness, leadModel, err := parseTeamHarnessModel(*lead, launch.ClaudeProvider)
	if err != nil {
		return exitcode.UsageError("invalid --lead: %v", err)
	}
	coderSeats, err := parseTeamDefaultCoders(*coders)
	if err != nil {
		return exitcode.UsageError("invalid --coders: %v", err)
	}
	defaults := teamDefaults{Launcher: *launcher, Seats: []board.TeamCreateSeat{{Type: "lead", Harness: leadHarness, Model: leadModel}}}
	defaults.Seats = append(defaults.Seats, coderSeats...)
	if _, err := amqhome.EnsureDir(); err != nil {
		return err
	}
	if err := writeTeamDefaults(path, defaults); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "Team defaults saved in %s.\n", path)
	return err
}
