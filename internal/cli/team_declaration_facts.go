package cli

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

func resolveDeclaredSeatFacts(record *team.Record, base string) error {
	rootPath := filepath.Join(base, record.Session)
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		return ActionRequiredError("open declared session %s: %v", record.Session, err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		return ActionRequiredError("open declared session %s: %v", record.Session, err)
	}
	defer func() { _ = root.Close() }()
	baseIdentity, err := fsq.SnapshotDeliveryRoot(base)
	if err != nil {
		return ActionRequiredError("open base roster identities: %v", err)
	}
	baseRoot, err := fsq.OpenDeliveryRoot(base, baseIdentity)
	if err != nil {
		return ActionRequiredError("open base roster identities: %v", err)
	}
	defer func() { _ = baseRoot.Close() }()
	baseRoster := roster.Read(base)
	sessionRoster := roster.ReadDeliveryRoot(root)
	declarations := roster.Declarations{baseRoster, sessionRoster}
	if err := declarations.Err(); err != nil {
		return ActionRequiredError("read the live roster: %v", err)
	}
	resolve := func(seat *team.Seat, lead bool) error {
		if err := fsq.ValidateHandle(seat.Handle); err != nil {
			return UsageError("handle %q: %v", seat.Handle, err)
		}
		if seat.Handle == reservedHumanHandle {
			return UsageError("handle %s is reserved for the owner and cannot be a declared seat", seat.Handle)
		}
		identityRoot := root
		switch {
		case (roster.Declarations{sessionRoster}).Declares(seat.Handle):
			// Session handles use session identity records.
		case (roster.Declarations{baseRoster}).Declares(seat.Handle):
			identityRoot = baseRoot
		default:
			return UsageError("handle %s is not in the live session or base roster", seat.Handle)
		}
		observed, readErr := agentidentity.ReadPinned(identityRoot, seat.Handle)
		live := readErr == nil
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return ActionRequiredError("identity for handle %s: %v", seat.Handle, readErr)
		}
		if live {
			if seat.Program != "" && seat.Program != observed.Harness {
				return UsageError("program for handle %s conflicts with its live identity %q", seat.Handle, observed.Harness)
			}
			seat.Program = observed.Harness
			if observed.Launch != nil {
				role := observed.Launch.Role
				if role == "coordinator" || lead && role != "" && role != "lead" || !lead && (role == "lead" || role == "consultant") {
					return UsageError("role for handle %s conflicts with its live identity role %q", seat.Handle, role)
				}
				if seat.Worktree != "" && observed.Launch.Cwd != "" {
					suppliedWorktree, err := cleanTeamDirectory(seat.Handle, "worktree", seat.Worktree)
					if err != nil {
						return err
					}
					observedWorktree, err := cleanTeamDirectory(seat.Handle, "worktree", observed.Launch.Cwd)
					if err != nil {
						return err
					}
					if suppliedWorktree != observedWorktree {
						return UsageError("worktree for handle %s conflicts with its live identity", seat.Handle)
					}
					seat.Worktree = suppliedWorktree
				} else if seat.Worktree == "" {
					seat.Worktree = observed.Launch.Cwd
				}
			}
		}
		if seat.Program == "" {
			return UsageError("program for handle %s is required; no live identity value is available", seat.Handle)
		}
		if seat.Model == "" {
			return UsageError("model for handle %s is required", seat.Handle)
		}
		if err := launch.ValidSeatModel(seat.Program, seat.Model); err != nil {
			return UsageError("model for handle %s: %v", seat.Handle, err)
		}
		if live && observed.Launch != nil && observed.Launch.Model != "" && observed.Launch.Model != seat.Model {
			return UsageError("model for handle %s conflicts with its live identity %q", seat.Handle, observed.Launch.Model)
		}
		worktree, err := cleanTeamDirectory(seat.Handle, "worktree", seat.Worktree)
		if err != nil {
			return err
		}
		seat.Worktree = worktree
		return nil
	}
	if err := resolve(&record.Lead, true); err != nil {
		return err
	}
	coderWorktrees := make(map[string]string, len(record.Coders))
	for i := range record.Coders {
		if err := resolve(&record.Coders[i], false); err != nil {
			return err
		}
		worktree := record.Coders[i].Worktree
		if other, exists := coderWorktrees[worktree]; exists {
			return UsageError("worktree for handle %s is already used by coder %s; coders must have distinct worktrees", record.Coders[i].Handle, other)
		}
		coderWorktrees[worktree] = record.Coders[i].Handle
	}
	if record.Repo != "" {
		repo, err := cleanTeamDirectory(record.Lead.Handle, "repo", record.Repo)
		if err != nil {
			return err
		}
		record.Repo = repo
	}
	repo, err := declaredMainWorktree(record.Lead.Worktree)
	if err == nil {
		if record.Repo != "" && record.Repo != repo {
			return UsageError("repo for handle %s conflicts with the lead repository's main worktree %q", record.Lead.Handle, repo)
		}
		record.Repo = repo
	} else if record.Repo == "" {
		return UsageError("repo for handle %s cannot be derived from %q: %v; use --repo", record.Lead.Handle, record.Lead.Worktree, err)
	}
	return nil
}

func declaredMainWorktree(leadWorktree string) (string, error) {
	if _, err := workspace.TopLevel(leadWorktree); err != nil {
		return "", err
	}
	worktrees, err := workspace.List(leadWorktree)
	if err != nil {
		return "", err
	}
	if len(worktrees) == 0 {
		return "", errors.New("git returned no worktrees")
	}
	main, err := filepath.EvalSymlinks(worktrees[0])
	if err != nil {
		return "", err
	}
	return filepath.Clean(main), nil
}

func cleanTeamDirectory(handle, field, path string) (string, error) {
	if path == "" {
		return "", UsageError("%s for handle %s is required; no live identity value is available", field, handle)
	}
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		return "", UsageError("%s for handle %s must be an absolute path", field, handle)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", UsageError("%s for handle %s: %v", field, handle, err)
	}
	if !info.IsDir() {
		return "", UsageError("%s for handle %s is not a directory", field, handle)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", UsageError("%s for handle %s: %v", field, handle, err)
	}
	if field == "worktree" {
		home, homeErr := os.UserHomeDir()
		if resolvedHome, err := filepath.EvalSymlinks(home); homeErr == nil && err == nil {
			home = resolvedHome
		}
		if resolved == string(filepath.Separator) || homeErr == nil && filepath.Clean(home) != "" && resolved == filepath.Clean(home) {
			return "", UsageError("worktree for handle %s must not be the filesystem root or home folder", handle)
		}
	}
	return filepath.Clean(resolved), nil
}
