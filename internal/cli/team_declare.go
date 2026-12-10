package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

const maxTeamDeclarationFileBytes = 256 << 10

type teamSeatPair struct {
	handle string
	value  string
}

type teamSeatPairs struct {
	single bool
	pairs  []teamSeatPair
}

func (p *teamSeatPairs) String() string { return "" }

func (p *teamSeatPairs) Set(raw string) error {
	if p.single && len(p.pairs) != 0 {
		return errors.New("flag may be used only once")
	}
	handle, value, ok := strings.Cut(raw, "=")
	handle = strings.TrimSpace(handle)
	if !ok || handle == "" || value == "" {
		return errors.New("expected HANDLE=VALUE")
	}
	if err := fsq.ValidateHandle(handle); err != nil {
		return err
	}
	p.pairs = append(p.pairs, teamSeatPair{handle: handle, value: value})
	return nil
}

func runTeamDeclare(args []string) error {
	flags := flag.NewFlagSet("team declare", flag.ContinueOnError)
	common := addCommonFlags(flags)
	var lead, coders, programs, worktrees teamSeatPairs
	lead.single = true
	flags.Var(&lead, "lead", "Team lead as HANDLE=MODEL (required unless --file)")
	flags.Var(&coders, "coder", "Coder as HANDLE=MODEL; repeat for each coder")
	flags.Var(&programs, "program", "Observed-program fallback as HANDLE=PROGRAM")
	flags.Var(&worktrees, "worktree", "Working-directory fallback as HANDLE=PATH")
	file := flags.String("file", "", "Read the declaration from a JSON file")
	repo := flags.String("repo", "", "Repository main worktree when Git cannot derive it")
	usage := usageWithFlags(flags, "amq team declare [options] <session>",
		"Declare the lead, coders, programs, worktrees, and exact models of an existing fleet.",
		"Handles must belong to the live session or base roster. Identity records supply observed facts; input may fill only missing facts and must not conflict.",
		"Models are validated by their provider's launch rule and stored exactly as supplied. History starts at declaration, never before it.")
	if handled, err := parseFlagsAllowPositionals(flags, args, usage); handled || err != nil {
		return err
	}
	if flags.NArg() != 1 || strings.TrimSpace(flags.Arg(0)) == "" {
		return UsageError("amq team declare requires exactly one session name")
	}
	if err := guardTeamRecordOwner(common.Root, common.Me); err != nil {
		return err
	}
	session := flags.Arg(0)
	record, err := teamDeclarationInput(session, *file, *repo, lead.pairs, coders.pairs, programs.pairs, worktrees.pairs)
	if err != nil {
		return err
	}
	_, base, err := resolveTeamSession(common, session)
	if err != nil {
		return err
	}
	existing, err := team.ReadRecord(base, session)
	switch {
	case err == nil:
		if existing.Origin != team.OriginDeclared || existing.State != "open" {
			return ActionRequiredError("%v: session %s cannot be declared again", team.ErrRecordExists, session)
		}
	case errors.Is(err, fs.ErrNotExist):
		// A new declaration gets its timestamp after all facts are validated.
	default:
		return ActionRequiredError("read team record for session %s: %v", session, err)
	}
	if err := resolveDeclaredSeatFacts(&record, base); err != nil {
		return err
	}
	record.CreatedUTC = time.Now().UTC().Format(time.RFC3339)
	if existing.Origin == team.OriginDeclared {
		record.CreatedUTC = existing.CreatedUTC
	}
	record, err = team.NewRecord(record)
	if err != nil {
		return UsageError("%v", err)
	}
	if err := team.EnsureRecord(base, record); err != nil {
		if errors.Is(err, team.ErrRecordExists) && existing.Origin == team.OriginDeclared {
			return ActionRequiredError("%v; close this team record and declare a new session", err)
		}
		if errors.Is(err, team.ErrRecordExists) || errors.Is(err, team.ErrRecordUnreadable) || errors.Is(err, team.ErrLaunchBindingExists) {
			return ActionRequiredError("%v", err)
		}
		return err
	}
	if common.JSON {
		return writeJSON(os.Stdout, map[string]any{
			"schema": "amq/team-record/v1", "action": "declared", "session": record.Session,
			"origin": record.Origin, "state": record.State, "created_utc": record.CreatedUTC,
			"repo": record.Repo, "lead": record.Lead, "coders": record.Coders,
		})
	}
	return writeStdoutLine(fmt.Sprintf("Declared %s. Model history starts at %s.", session, record.CreatedUTC))
}

func teamDeclarationInput(session, file, repo string, lead, coders, programs, worktrees []teamSeatPair) (team.Record, error) {
	var record team.Record
	if file != "" {
		if len(lead)+len(coders)+len(programs)+len(worktrees) != 0 {
			return record, UsageError("--file cannot be combined with --lead, --coder, --program, or --worktree")
		}
		data, err := fsq.ReadRegularNoFollowBounded(file, maxTeamDeclarationFileBytes)
		if err != nil {
			return record, UsageError("read team declaration file: %v", err)
		}
		if !utf8.Valid(data) {
			return record, UsageError("invalid team declaration file: input is not valid UTF-8")
		}
		if err := launchapi.RejectDuplicateJSONKeys(json.NewDecoder(bytes.NewReader(data))); err != nil {
			return record, UsageError("invalid team declaration file: %v", err)
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&record); err != nil {
			return record, UsageError("invalid team declaration file: %v", err)
		}
		if err := decoder.Decode(&struct{}{}); err != io.EOF {
			return record, UsageError("invalid team declaration file: trailing JSON")
		}
		if record.CreatedUTC != "" || record.ClosedUTC != "" || record.SubjectDigest != "" {
			return record, UsageError("declaration timestamps and subject digest are owned by internal/team")
		}
		if record.Origin != "" && record.Origin != team.OriginDeclared {
			return record, UsageError("declaration origin must be declared")
		}
		if record.State != "" && record.State != "open" {
			return record, UsageError("declaration state must be open")
		}
		for _, seat := range append([]team.Seat{record.Lead}, record.Coders...) {
			if len(seat.Models) != 0 {
				return record, UsageError("declaration model history is owned by internal/team")
			}
		}
	} else {
		if len(lead) != 1 {
			return record, UsageError("--lead HANDLE=MODEL is required unless --file is used")
		}
		record.Lead = team.Seat{Handle: lead[0].handle, Model: lead[0].value}
		for _, pair := range coders {
			record.Coders = append(record.Coders, team.Seat{Handle: pair.handle, Model: pair.value})
		}
		if err := applyTeamSeatPairs(&record, programs, worktrees); err != nil {
			return record, err
		}
	}
	if record.Schema == 0 {
		record.Schema = team.SchemaVersion
	}
	if record.Name == "" {
		record.Name = session
	}
	if record.Session == "" {
		record.Session = session
	}
	if record.Name != session || record.Session != session {
		return record, UsageError("declaration name and session must both equal %q", session)
	}
	if repo != "" {
		if record.Repo != "" && filepath.Clean(record.Repo) != filepath.Clean(repo) {
			return record, UsageError("--repo conflicts with the declaration file's repo")
		}
		record.Repo = repo
	}
	record.Origin = team.OriginDeclared
	record.State = "open"
	return record, nil
}

func applyTeamSeatPairs(record *team.Record, programs, worktrees []teamSeatPair) error {
	apply := func(pairs []teamSeatPair, field string) error {
		for _, pair := range pairs {
			found := false
			for i, seat := range append([]team.Seat{record.Lead}, record.Coders...) {
				if seat.Handle != pair.handle {
					continue
				}
				found = true
				value := seat.Program
				if field == "worktree" {
					value = seat.Worktree
				}
				if value != "" {
					return UsageError("duplicate %s for handle %s", field, pair.handle)
				}
				if field == "program" {
					seat.Program = pair.value
				} else {
					seat.Worktree = pair.value
				}
				if i == 0 {
					record.Lead = seat
				} else {
					record.Coders[i-1] = seat
				}
			}
			if !found {
				return UsageError("%s supplied for undeclared handle %s", field, pair.handle)
			}
		}
		return nil
	}
	if err := apply(programs, "program"); err != nil {
		return err
	}
	return apply(worktrees, "worktree")
}
