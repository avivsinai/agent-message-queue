package launch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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

// ErrDeclaredReservation identifies a declared-name refusal at a launch boundary.
var ErrDeclaredReservation = errors.New("declared team name reservation")

type declaredReservationError struct {
	session string
	message string
	cause   error
}

func (err *declaredReservationError) Error() string {
	if err.message != "" {
		return err.message
	}
	return fmt.Sprintf("session %s has a declared team name reservation; launch into a new session", err.session)
}

func (err *declaredReservationError) Unwrap() error { return err.cause }
func (err *declaredReservationError) Is(target error) bool {
	return target == ErrDeclaredReservation
}

func declaredReservationPublicMessage(err error) (string, bool) {
	var reservation *declaredReservationError
	if !errors.As(err, &reservation) {
		return "", false
	}
	return declaredReservationPublicText(reservation.session), true
}

func declaredReservationPublicText(session string) string {
	return fmt.Sprintf("session %s is reserved by a declared team; launch into a new session", session)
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
	present, err := readDeclaration(root, DeclaredFactPath, session)
	if err != nil {
		return declaredFactError(session, err)
	}
	if !present {
		return nil
	}
	return fmt.Errorf("team %s has a declared team record; close it with %s or launch into a new session", session,
		commandLine("", nil, []string{"amq", "team", "close", "--root", filepath.Dir(root.Base()), session}))
}

// DeclaredReservationPath returns the base-root reservation for one session
// name. It survives removal of the child session directory.
func DeclaredReservationPath(session string) string {
	sum := sha256.Sum256([]byte(session))
	return filepath.Join(bindingDirectory, "declared-"+hex.EncodeToString(sum[:12])+".json")
}

// WriteDeclaredReservation durably reserves a declared team name in the base
// root. The caller holds WithSessionCreationLock for this session.
func WriteDeclaredReservation(root *fsq.DeliveryRoot, session string) error {
	if root == nil {
		return fmt.Errorf("missing pinned base root")
	}
	if err := fsq.ValidateHandle(session); err != nil {
		return err
	}
	data, err := json.Marshal(declaredFact{Version: declaredFactVersion, Team: session})
	if err != nil {
		return err
	}
	path := DeclaredReservationPath(session)
	_, err = root.WriteFileAtomic(bindingDirectory, filepath.Base(path), append(data, '\n'), 0o600)
	return err
}

// CheckDeclaredReservation refuses reuse of a declared name even when its
// child directory is absent. Creation callers hold WithSessionCreationLock.
func CheckDeclaredReservation(root *fsq.DeliveryRoot, session string) error {
	if root == nil {
		return fmt.Errorf("missing pinned base root")
	}
	if err := fsq.ValidateHandle(session); err != nil {
		return err
	}
	present, err := readDeclaration(root, DeclaredReservationPath(session), session)
	if err != nil {
		return &declaredReservationError{session: session, cause: err, message: fmt.Sprintf("session %s: declared reservation state cannot be read; fix permissions of %s: %v", session, filepath.Join(root.Base(), bindingDirectory), err)}
	}
	if !present {
		return nil
	}
	return &declaredReservationError{session: session}
}

func checkDeclaredReservationForSession(root *fsq.DeliveryRoot) error {
	// A session root reached through a symlink alias keeps the real child's name.
	sessionPath, err := filepath.EvalSymlinks(root.Base())
	if err != nil {
		return err
	}
	session := filepath.Base(sessionPath)
	if fsq.ValidateHandle(session) != nil {
		// Apply validates the real base before using an internal staging alias.
		return nil
	}
	basePath := filepath.Dir(sessionPath)
	identity, err := fsq.SnapshotDeliveryRoot(basePath)
	if err != nil {
		return err
	}
	base, err := fsq.OpenDeliveryRoot(basePath, identity)
	if err != nil {
		return err
	}
	defer func() { _ = base.Close() }()
	child, err := base.Stat(session)
	if err != nil {
		return err
	}
	if !os.SameFile(child, root.FileInfo()) {
		return fmt.Errorf("session %s changed while its declared reservation was checked", session)
	}
	return CheckDeclaredReservation(base, session)
}

func readDeclaration(root *fsq.DeliveryRoot, path, session string) (bool, error) {
	file, info, err := root.OpenRegularNoFollow(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = file.Close() }()
	if info.Mode().Perm() != 0o600 || info.Size() > maxDeclaredFactBytes {
		return false, fmt.Errorf("invalid size or permissions")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxDeclaredFactBytes+1))
	if err != nil {
		return false, err
	}
	if len(data) > maxDeclaredFactBytes {
		return false, fmt.Errorf("fact exceeds %d bytes", maxDeclaredFactBytes)
	}
	if err := format.RejectDuplicateJSONKeysFold(data, "$"); err != nil {
		return false, err
	}
	var fact declaredFact
	if err := decodeStrict(data, &fact); err != nil {
		return false, err
	}
	if fact.Version != declaredFactVersion || fsq.ValidateHandle(fact.Team) != nil || fact.Team != session {
		return false, fmt.Errorf("unsupported version or team identity")
	}
	return true, nil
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
	// A seat's lock file stays for the life of the session and is no launch.
	entries = slices.DeleteFunc(entries, func(entry fs.DirEntry) bool {
		return strings.HasSuffix(entry.Name(), executionLockSuffix)
	})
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
