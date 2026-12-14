package launch

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	DeclaredFactPath     = bindingDirectory + "/declared.json"
	declaredFactVersion  = 1
	declaredFactFilename = "declared.json"
	maxDeclaredFactBytes = 4 << 10
)

type declaredFact struct {
	Version int    `json:"version"`
	Team    string `json:"team"`
}

// WriteDeclaredFact publishes the launch-owned declaration marker atomically
// under the session launch lease. Team records refer to DeclaredFactPath.
func WriteDeclaredFact(root *fsq.DeliveryRoot, lease *Lease, team string) error {
	if err := lease.authorizeWrite(root); err != nil {
		return err
	}
	if err := fsq.ValidateHandle(team); err != nil {
		return err
	}
	if team != filepath.Base(root.Base()) {
		return fmt.Errorf("declared fact team %q does not match session root", team)
	}
	data, err := json.Marshal(declaredFact{Version: declaredFactVersion, Team: team})
	if err != nil {
		return err
	}
	_, err = root.WriteFileAtomic(bindingDirectory, declaredFactFilename, append(data, '\n'), 0o600)
	return err
}

// checkDeclaredFact allows legacy sessions without a fact, but refuses every
// present unreadable or invalid fact. The launch lease is already held here.
func checkDeclaredFact(root *fsq.DeliveryRoot) error {
	session := filepath.Base(root.Base())
	file, info, err := root.OpenRegularNoFollow(DeclaredFactPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return declaredFactError(session, err)
	}
	defer func() { _ = file.Close() }()
	if info.Mode().Perm() != 0o600 || info.Size() > maxDeclaredFactBytes {
		return declaredFactError(session, fmt.Errorf("invalid size or permissions"))
	}
	data, err := io.ReadAll(io.LimitReader(file, maxDeclaredFactBytes+1))
	if err != nil {
		return declaredFactError(session, err)
	}
	if len(data) > maxDeclaredFactBytes {
		return declaredFactError(session, fmt.Errorf("fact exceeds %d bytes", maxDeclaredFactBytes))
	}
	if err := format.RejectDuplicateJSONKeysFold(data, "$"); err != nil {
		return declaredFactError(session, err)
	}
	var fact declaredFact
	if err := decodeStrict(data, &fact); err != nil {
		return declaredFactError(session, err)
	}
	if fact.Version != declaredFactVersion || fsq.ValidateHandle(fact.Team) != nil || fact.Team != session {
		return declaredFactError(session, fmt.Errorf("unsupported version or team identity"))
	}
	return fmt.Errorf("team %s has a declared team record; close it with amq team close %s or launch into a new session", session, session)
}

func declaredFactError(session string, err error) error {
	return fmt.Errorf("team %s: declared fact invalid; re-run amq team declare to record it: %v", session, err)
}

// CheckDeclarationRecovery refuses unresolved launch state before a team is
// declared. The lease proves this inspection is serialized with launch writers.
func CheckDeclarationRecovery(root *fsq.DeliveryRoot, lease *Lease, session string) error {
	if err := lease.authorizeWrite(root); err != nil {
		return err
	}
	if err := fsq.ValidateHandle(session); err != nil {
		return err
	}
	journalRemedy := fmt.Sprintf("amq cleanup --launch-journal --root %s --dry-run", shellQuote(root.Base()))
	if _, err := LoadJournal(root); err == nil {
		return fmt.Errorf("session %s has an unresolved launch journal; inspect it with %s and resolve it before declaring the team", session, journalRemedy)
	} else if !errors.Is(err, fs.ErrNotExist) {
		if _, _, readErr := readJournalUnvalidated(root); readErr != nil {
			return fmt.Errorf("session %s keeps an unreadable launch journal that no cleanup command removes: %v; declare the fleet in a new session", session, readErr)
		}
		return fmt.Errorf("cannot verify the launch journal for session %s: %v; inspect it with %s and resolve it before declaring the team", session, err, journalRemedy)
	}
	entries, err := root.ReadDir(executionDirectory)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return declarationExecutionWithoutCleanup(session, "", "")
	}
	if len(entries) > 0 {
		entry := entries[0]
		handle, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || fsq.ValidateHandle(handle) != nil {
			return declarationExecutionWithoutCleanup(session, "", "")
		}
		ticket, err := LoadExecutionTicket(root, handle)
		if err != nil {
			return declarationExecutionWithoutCleanup(session, handle, "")
		}
		if _, err := InspectExecutionCleanup(root, handle); err != nil {
			return declarationExecutionWithoutCleanup(session, handle, string(ticket.State))
		}
		return fmt.Errorf("session %s has an open executable launch ticket for %s; resolve it with amq cleanup --launch-execution %s --root %s --dry-run before declaring the team", session, handle, handle, shellQuote(root.Base()))
	}
	return nil
}

func declarationExecutionWithoutCleanup(session, handle, state string) error {
	if handle == "" {
		return fmt.Errorf("session %s keeps launch execution state that no cleanup command removes; declare the fleet in a new session", session)
	}
	if state == "" {
		return fmt.Errorf("session %s keeps unreadable launch execution state for %s that no cleanup command removes; declare the fleet in a new session", session, handle)
	}
	return fmt.Errorf("session %s keeps launch execution state for %s (state %s) that no cleanup command removes; declare the fleet in a new session", session, handle, state)
}
