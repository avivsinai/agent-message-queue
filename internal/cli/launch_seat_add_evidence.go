package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

func collectSeatAddEvidence(root *fsq.DeliveryRoot, request *launch.SeatAddRequest) (team.Record, error) {
	base := filepath.Dir(root.Base())
	record, err := team.ReadRecord(base, request.Session)
	if err == nil {
		request.HasTeamRecord = true
		request.RecordedCoders = len(record.Coders)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return team.Record{}, fmt.Errorf("read team record: %w", err)
	}
	if entries, err := root.ReadDir("agents"); err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				request.Mailboxes = append(request.Mailboxes, entry.Name())
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return team.Record{}, err
	}
	if entries, err := os.ReadDir(filepath.Join(request.ProjectRoot, ".worktrees")); err == nil {
		for _, entry := range entries {
			request.Worktrees = append(request.Worktrees, entry.Name())
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return team.Record{}, err
	}
	if entries, err := root.ReadDir("meta/launch/executions"); err == nil {
		for _, entry := range entries {
			handle := strings.TrimSuffix(entry.Name(), ".json")
			if _, err := launch.LoadExecutionTicket(root, handle); err != nil {
				return team.Record{}, fmt.Errorf("read launch ticket for %s: %w", handle, err)
			}
			request.TicketHandles = append(request.TicketHandles, handle)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return team.Record{}, err
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return team.Record{}, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == request.Session {
			continue
		}
		otherRoot := filepath.Join(base, entry.Name())
		identity, err := fsq.SnapshotDeliveryRoot(otherRoot)
		if err != nil {
			return team.Record{}, fmt.Errorf("inspect session %s: %w", entry.Name(), err)
		}
		other, err := fsq.OpenDeliveryRoot(otherRoot, identity)
		if err != nil {
			return team.Record{}, fmt.Errorf("inspect session %s: %w", entry.Name(), err)
		}
		err = checkSharedSeatAddProject(other, entry.Name(), request.ProjectRoot)
		closeErr := other.Close()
		if err != nil {
			return team.Record{}, err
		}
		if closeErr != nil {
			return team.Record{}, closeErr
		}
	}
	return record, nil
}

func checkSharedSeatAddProject(root *fsq.DeliveryRoot, session, projectRoot string) error {
	state, err := root.ClassifyLayout()
	if err != nil {
		return fmt.Errorf("inspect session %s: %w", session, err)
	}
	if state != fsq.LayoutInitialized {
		return nil
	}
	tickets := 0
	if entries, err := root.ReadDir("meta/launch/executions"); err == nil {
		for _, entry := range entries {
			tickets++
			handle := strings.TrimSuffix(entry.Name(), ".json")
			ticket, err := launch.LoadExecutionTicket(root, handle)
			if err != nil {
				return fmt.Errorf("inspect launch ticket in session %s: %w", session, err)
			}
			same, err := sameCanonicalProject(ticket.ProjectRoot, projectRoot)
			if err != nil {
				return fmt.Errorf("compare project ticket in session %s: %w", session, err)
			}
			if same {
				return ActionRequiredError("project is already attached to session %s; add the coder there", session)
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if _, err := launch.LoadBinding(root); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("inspect launch binding in session %s: %w", session, err)
	}
	if tickets == 0 {
		return fmt.Errorf("session %s has a binding but no readable project ticket", session)
	}
	return nil
}

func sameCanonicalProject(left, right string) (bool, error) {
	if left == "" || right == "" {
		return false, errors.New("project path is empty")
	}
	leftReal, err := filepath.EvalSymlinks(left)
	if err != nil {
		return false, err
	}
	rightReal, err := filepath.EvalSymlinks(right)
	if err != nil {
		return false, err
	}
	return leftReal == rightReal, nil
}
