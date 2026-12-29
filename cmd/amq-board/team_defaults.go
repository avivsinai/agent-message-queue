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
	"slices"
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
	if !found || !modelFound || err != nil || count < 0 || count > board.TeamCreateMaxFollowers || harness == "" || model == "" {
		return nil, fmt.Errorf("expected N:harness:full-model-id with N from 0 to %d", board.TeamCreateMaxFollowers)
	}
	seats := make([]board.TeamCreateSeat, 0, count)
	for range count {
		seats = append(seats, board.TeamCreateSeat{Type: "coder", Harness: harness, Model: model})
	}
	return seats, nil
}

// parseTeamSeats reads harness:full-model-id values as seats of one type, in
// the order of the values.
func parseTeamSeats(seatType string, values []string) ([]board.TeamCreateSeat, error) {
	seats := make([]board.TeamCreateSeat, 0, len(values))
	for _, value := range values {
		harness, model, err := parseTeamHarnessModel(value, "")
		if err != nil {
			return nil, errors.New("expected harness:full-model-id")
		}
		seats = append(seats, board.TeamCreateSeat{Type: seatType, Harness: harness, Model: model})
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

const teamDefaultsRepairHint = "fix with amq team defaults --lead [harness:]model (--coders N:harness:model | --coder harness:model ...) [--consultant harness:model] --launcher LAUNCHER, or amq team defaults --reset"

func invalidTeamDefaults(field string, err error) error {
	return fmt.Errorf("invalid team defaults %s: %w; %s", field, err, teamDefaultsRepairHint)
}

func readTeamDefaults(path string) (teamDefaults, bool, error) {
	original, _, found, err := readTeamDefaultsRaw(path)
	if err != nil || !found {
		return teamDefaults{}, found, err
	}
	var document map[string]json.RawMessage
	if err := format.RejectDuplicateJSONKeysFold(original, "$"); err != nil {
		return teamDefaults{}, true, invalidTeamDefaults("document", err)
	}
	if err := json.Unmarshal(original, &document); err != nil || document == nil {
		return teamDefaults{}, true, fmt.Errorf("team defaults must be a JSON object; %s", teamDefaultsRepairHint)
	}
	decode := func(seats, launcher json.RawMessage) (board.TeamCreateRequest, error) {
		requestJSON, err := json.Marshal(map[string]json.RawMessage{
			"schema_version": json.RawMessage("2"), "name": json.RawMessage(`"defaults"`),
			"repository": json.RawMessage(`"defaults"`), "mission": json.RawMessage(`"Validate defaults."`),
			"seats": seats, "launcher": launcher,
		})
		if err != nil {
			return board.TeamCreateRequest{}, err
		}
		return board.DecodeTeamCreatePayload(string(requestJSON))
	}
	validLead := json.RawMessage(`{"type":"lead","harness":"claude","model":"claude-opus-5-5"}`)
	validLauncher := json.RawMessage(`"tmux"`)
	var seatRows []json.RawMessage
	if err := json.Unmarshal(document["seats"], &seatRows); err != nil {
		return teamDefaults{}, true, invalidTeamDefaults("seats", err)
	}
	for i, seat := range seatRows {
		rows := []json.RawMessage{seat}
		if i > 0 {
			rows = []json.RawMessage{validLead, seat}
		}
		seats, _ := json.Marshal(rows)
		if _, err := decode(seats, validLauncher); err != nil {
			return teamDefaults{}, true, invalidTeamDefaults(fmt.Sprintf("seats[%d]", i), err)
		}
	}
	validSeats, _ := json.Marshal([]json.RawMessage{validLead})
	if _, err := decode(validSeats, document["launcher"]); err != nil {
		return teamDefaults{}, true, invalidTeamDefaults("launcher", err)
	}
	request, err := decode(document["seats"], document["launcher"])
	if err != nil {
		return teamDefaults{}, true, invalidTeamDefaults("seats", err)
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
		return nil, 0, true, fmt.Errorf("team-defaults.json mode is %04o, want 0600; run chmod 600 %s", info.Mode().Perm(), path)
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
	var coderValues teamNewChoiceList
	flags.Var(&coderValues, "coder", "coder as harness:full-model-id, in place of --coders; repeat for each coder")
	var consultantValues teamNewChoiceList
	flags.Var(&consultantValues, "consultant", "consultant as harness:full-model-id; repeat for each consultant")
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
		if *lead != "" || *coders != "" || len(coderValues) != 0 || len(consultantValues) != 0 || *launcher != "" {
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
	codersGiven := false
	flags.Visit(func(f *flag.Flag) { codersGiven = codersGiven || f.Name == "coders" })
	if codersGiven && len(coderValues) != 0 {
		return exitcode.UsageError("--coder cannot be combined with --coders")
	}
	if *lead == "" || *coders == "" && len(coderValues) == 0 || *launcher == "" {
		return exitcode.UsageError("--lead, --coders or --coder, and --launcher are required; use --reset alone to remove defaults")
	}
	leadHarness, leadModel, err := parseTeamHarnessModel(*lead, launch.ClaudeProvider)
	if err != nil {
		return exitcode.UsageError("invalid --lead: %v", err)
	}
	var coderSeats []board.TeamCreateSeat
	if *coders != "" {
		if coderSeats, err = parseTeamDefaultCoders(*coders); err != nil {
			return exitcode.UsageError("invalid --coders: %v", err)
		}
	} else if coderSeats, err = parseTeamSeats("coder", coderValues); err != nil {
		return exitcode.UsageError("invalid --coder: %v", err)
	}
	if slices.Contains(consultantValues, "none") {
		return exitcode.UsageError("invalid --consultant: none is only valid for amq team new")
	}
	consultantSeats, err := parseTeamSeats("consultant", consultantValues)
	if err != nil {
		return exitcode.UsageError("invalid --consultant: %v", err)
	}
	defaults := teamDefaults{Launcher: *launcher, Seats: []board.TeamCreateSeat{{Type: "lead", Harness: leadHarness, Model: leadModel}}}
	defaults.Seats = append(defaults.Seats, consultantSeats...)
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
