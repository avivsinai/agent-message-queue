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
	declarations := roster.Declarations{roster.Read(base), roster.ReadDeliveryRoot(root)}
	if err := declarations.Err(); err != nil {
		return ActionRequiredError("read the live roster: %v", err)
	}
	resolve := func(seat *team.Seat, lead bool) error {
		if !declarations.Declares(seat.Handle) {
			return UsageError("handle %s is not in the live session or base roster", seat.Handle)
		}
		observed, readErr := agentidentity.ReadPinned(root, seat.Handle)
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
				if role == "coordinator" || lead && role != "" && role != "lead" || !lead && role == "lead" {
					return UsageError("role for handle %s conflicts with its live identity role %q", seat.Handle, role)
				}
				if seat.Worktree != "" && observed.Launch.Cwd != "" && filepath.Clean(seat.Worktree) != filepath.Clean(observed.Launch.Cwd) {
					return UsageError("worktree for handle %s conflicts with its live identity", seat.Handle)
				}
				if seat.Worktree == "" {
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
	for i := range record.Coders {
		if err := resolve(&record.Coders[i], false); err != nil {
			return err
		}
	}
	if record.Repo != "" {
		repo, err := cleanTeamDirectory(record.Lead.Handle, "repo", record.Repo)
		if err != nil {
			return err
		}
		record.Repo = repo
	}
	top, err := workspace.TopLevel(record.Lead.Worktree)
	if err == nil {
		top = filepath.Clean(top)
		if record.Repo != "" && record.Repo != top {
			return UsageError("repo for handle %s conflicts with the lead worktree's Git root %q", record.Lead.Handle, top)
		}
		record.Repo = top
	} else if record.Repo == "" {
		return UsageError("repo for handle %s cannot be derived from %q: %v; use --repo", record.Lead.Handle, record.Lead.Worktree, err)
	}
	return nil
}

func cleanTeamDirectory(handle, field, path string) (string, error) {
	if path == "" {
		return "", UsageError("%s for handle %s is required; no live identity value is available", field, handle)
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", UsageError("%s for handle %s must be a clean absolute path", field, handle)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", UsageError("%s for handle %s: %v", field, handle, err)
	}
	if !info.IsDir() {
		return "", UsageError("%s for handle %s is not a directory", field, handle)
	}
	return path, nil
}
