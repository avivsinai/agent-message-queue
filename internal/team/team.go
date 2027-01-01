// Package team persists team records without owning worktrees or harness execution.
package team

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

const (
	SchemaVersion  = 1
	OriginLaunched = "launched"
	OriginDeclared = "declared"
	maxNameBytes   = 40
	maxRecordBytes = 256 << 10
	layerDir       = "extensions/amq-team"
	teamsDir       = layerDir + "/teams"
)

var (
	// ErrRecordExists preserves an existing different record for explicit recovery.
	ErrRecordExists = errors.New("team record already exists")
	// ErrRecordUnreadable separates corrupt record content from other filesystem errors.
	ErrRecordUnreadable = errors.New("team record is unreadable")
	// ErrLaunchBindingExists prevents declarations from replacing managed launch state.
	ErrLaunchBindingExists = errors.New("managed launch state exists")
)

// Seat stores the declared handle, program, model and working directory.
type Seat struct {
	Handle   string      `json:"handle"`
	Role     string      `json:"role,omitempty"`
	Program  string      `json:"program"`
	Model    string      `json:"model,omitempty"`
	Models   []SeatModel `json:"models,omitempty"`
	Worktree string      `json:"worktree"`
}

// Record identifies a team's committed queue session and declared seats.
// Launched open records bind to the launch subject. Declared open records
// have no launch subject and admit the handles of existing, unmanaged fleets.
type Record struct {
	Schema          int    `json:"schema"`
	Name            string `json:"name"`
	Repo            string `json:"repo"`
	Session         string `json:"session"`
	State           string `json:"state"`
	Origin          string `json:"origin,omitempty"`
	SubjectDigest   string `json:"subject_digest,omitempty"`
	DeclarationFact string `json:"declaration_fact,omitempty"`
	Coordinator     string `json:"coordinator,omitempty"`
	Lead            Seat   `json:"lead"`
	Coders          []Seat `json:"coders"`
	CreatedUTC      string `json:"created_utc"`
	ClosedUTC       string `json:"closed_utc,omitempty"`
}

// seats is the single seat iteration order. Every seat class belongs here so
// identity validation and model history cannot omit a class.
func (record Record) seats() []Seat {
	seats := make([]Seat, 0, len(record.Coders)+1)
	seats = append(seats, record.Lead)
	return append(seats, record.Coders...)
}

func (record *Record) setSeat(index int, seat Seat) {
	switch {
	case index == 0:
		record.Lead = seat
	case index <= len(record.Coders):
		record.Coders[index-1] = seat
	}
}

// SkippedRecord identifies a file that List could not validate.
type SkippedRecord struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// ListResult keeps invalid files visible beside the valid records.
type ListResult struct {
	Teams   []Record        `json:"teams"`
	Skipped []SkippedRecord `json:"skipped"`
}

// List returns valid records in name order. Use ReadAll to surface corrupt records.
func List(rootPath string) ([]Record, error) {
	listing, err := ReadAll(rootPath)
	return listing.Teams, err
}

// RecordEntryExists reports whether any filesystem entry uses the record name.
// Corrupt files, directories, and symlinks count as present so callers fail closed.
func RecordEntryExists(rootPath, name string) (bool, error) {
	if err := validName(name); err != nil {
		return false, err
	}
	root, err := openBaseRoot(rootPath)
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	layer, teams, err := openTeamDirs(root, false)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = layer.Close() }()
	defer func() { _ = teams.Close() }()
	if _, err := teams.Lstat(name + ".json"); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// ReadAll separates invalid records from valid ones. It never repairs records.
func ReadAll(rootPath string) (ListResult, error) {
	listing := ListResult{Teams: []Record{}, Skipped: []SkippedRecord{}}
	root, err := openBaseRoot(rootPath)
	if err != nil {
		return listing, err
	}
	defer func() { _ = root.Close() }()
	layer, teams, err := openTeamDirs(root, false)
	if errors.Is(err, fs.ErrNotExist) {
		return listing, nil
	}
	if err != nil {
		return listing, err
	}
	defer func() { _ = layer.Close() }()
	defer func() { _ = teams.Close() }()
	entries, err := teams.ReadDir(".")
	if err != nil {
		return listing, err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		record, err := readRecord(teams, entry.Name())
		if err == nil && record.Name+".json" != entry.Name() {
			err = errors.New("file name does not match record name")
		}
		if err == nil {
			listing.Teams = append(listing.Teams, record)
			continue
		}
		listing.Skipped = append(listing.Skipped, SkippedRecord{Name: entry.Name(), Reason: err.Error()})
	}
	slices.SortFunc(listing.Teams, func(a, b Record) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(listing.Skipped, func(a, b SkippedRecord) int { return strings.Compare(a.Name, b.Name) })
	return listing, nil
}

func readRecord(teams *fsq.DeliveryRoot, name string) (Record, error) {
	record, _, err := readRecordRaw(teams, name)
	return record, err
}

func readRecordRaw(teams *fsq.DeliveryRoot, name string) (Record, []byte, error) {
	file, _, err := teams.OpenRegularNoFollow(name)
	if err != nil {
		return Record{}, nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxRecordBytes+1))
	if err != nil {
		return Record{}, nil, err
	}
	if len(data) > maxRecordBytes {
		return Record{}, nil, fmt.Errorf("%w: team record exceeds 256 KiB", ErrRecordUnreadable)
	}
	record, err := decodeRecord(data)
	if err != nil {
		return Record{}, nil, fmt.Errorf("%w: %v", ErrRecordUnreadable, err)
	}
	return record, data, nil
}

func decodeRecord(data []byte) (Record, error) {
	var record Record
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&record); err != nil {
		return record, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return record, errors.New("trailing JSON")
	}
	record.Origin = record.origin()
	record.initModelHistory()
	if err := record.validate(); err != nil {
		return record, err
	}
	return record, record.validateCurrentModels()
}

// origin defaults only in-process legacy records. A read never repairs a file.
func (record Record) origin() string {
	if record.Origin == "" {
		return OriginLaunched
	}
	return record.Origin
}

func (record Record) validate() error {
	origin := record.origin()
	if origin != OriginLaunched && origin != OriginDeclared {
		return fmt.Errorf("invalid team origin %q", record.Origin)
	}
	if origin == OriginLaunched && record.DeclarationFact != "" {
		return errors.New("launched team must not have a declaration fact")
	}
	if origin == OriginDeclared && record.DeclarationFact != "" && record.DeclarationFact != launch.DeclaredFactPath {
		return errors.New("invalid declaration fact path")
	}
	if record.Schema != SchemaVersion {
		return fmt.Errorf("unsupported schema %d", record.Schema)
	}
	if record.Coordinator != "" {
		if err := fsq.ValidateHandle(record.Coordinator); err != nil {
			return fmt.Errorf("invalid team coordinator: %w", err)
		}
	}
	if err := validName(record.Name); err != nil {
		return err
	}
	if record.Session != record.Name {
		return errors.New("team session must match its name")
	}
	switch record.State {
	case "open", "closed":
	default:
		return fmt.Errorf("invalid team state %q", record.State)
	}
	created, err := strictUTCTime(record.CreatedUTC)
	if err != nil {
		return fmt.Errorf("invalid team creation time: %w", err)
	}
	if record.State == "open" && origin == OriginLaunched && record.SubjectDigest == "" {
		return errors.New("open launched team lacks its launch subject")
	}
	if record.State == "open" && origin == OriginDeclared && record.SubjectDigest != "" {
		return errors.New("open declared team must not have a launch subject")
	}
	if record.SubjectDigest != "" {
		if err := launchapi.ValidateDigest(record.SubjectDigest); err != nil {
			return fmt.Errorf("invalid team launch subject: %w", err)
		}
	}
	if record.State == "closed" && record.ClosedUTC == "" {
		return errors.New("closed team lacks its closure time")
	}
	if record.State != "closed" && record.ClosedUTC != "" {
		return errors.New("only a closed team may have a closure time")
	}
	if record.ClosedUTC != "" {
		closed, err := strictUTCTime(record.ClosedUTC)
		if err != nil {
			return fmt.Errorf("invalid team closure time: %w", err)
		}
		if closed.Before(created) {
			return errors.New("team closure precedes its creation")
		}
	}
	if !cleanAbsolute(record.Repo) {
		return errors.New("repo must be a clean absolute path")
	}
	seats := record.seats()
	roleAware := false
	for _, seat := range seats {
		roleAware = roleAware || seat.Role != ""
	}
	declaredHandles := map[string]struct{}{}
	for i, seat := range seats {
		var validHandle bool
		validWorktree := cleanAbsolute(seat.Worktree)
		if origin == OriginDeclared {
			validHandle = seat.Role == "" && fsq.ValidateHandle(seat.Handle) == nil && seat.Handle != thread.HumanHandle
			if _, exists := declaredHandles[seat.Handle]; exists {
				return fmt.Errorf("duplicate declared seat handle %q", seat.Handle)
			}
			declaredHandles[seat.Handle] = struct{}{}
		} else if !roleAware {
			want := fmt.Sprintf("%s-%d", record.Name, i)
			if i == 0 {
				want = record.Name + "-lead"
			}
			validHandle = seat.Handle == want
		} else {
			if _, exists := declaredHandles[seat.Handle]; exists {
				return fmt.Errorf("duplicate launched seat handle %q", seat.Handle)
			}
			declaredHandles[seat.Handle] = struct{}{}
			if i == 0 {
				validHandle = seat.Handle == record.Name+"-lead" && seat.Role == ""
				validWorktree = seat.Worktree == record.Repo
			} else {
				switch seat.Role {
				case "":
					number, ok := launchedSeatNumber(seat.Handle, record.Name+"-")
					validHandle = ok
					validWorktree = ok && seat.Worktree == filepath.Join(record.Repo, ".worktrees", fmt.Sprintf("%s-coder-%d", record.Name, number))
				case "consultant":
					number, ok := launchedSeatNumber(seat.Handle, record.Name+"-consultant-")
					validHandle = ok && number <= 9999
					validWorktree = seat.Worktree == record.Repo
				}
			}
		}
		if !validHandle || !plainText(seat.Program, true) || !plainText(seat.Model, i > 0) || !validWorktree {
			return fmt.Errorf("invalid seat %d", i)
		}
		var previous time.Time
		for _, entry := range seat.Models {
			since, err := strictUTCTime(entry.Since)
			if err != nil || !plainText(entry.Model, i > 0) || since.Before(created) || (!previous.IsZero() && since.Before(previous)) {
				return fmt.Errorf("invalid model history for seat %d", i)
			}
			previous = since
		}
	}
	return nil
}

// validateCurrentModels applies to immutable stored records and final writes,
// not to an incoming record whose model change still needs its history append.
func (record Record) validateCurrentModels() error {
	for i, seat := range record.seats() {
		if len(seat.Models) > 0 && seat.Models[len(seat.Models)-1].Model != seat.Model {
			return fmt.Errorf("model history for seat %d does not end at the current model", i)
		}
	}
	return nil
}

func launchedSeatNumber(handle, prefix string) (int, bool) {
	if !strings.HasPrefix(handle, prefix) {
		return 0, false
	}
	text := strings.TrimPrefix(handle, prefix)
	number, err := strconv.Atoi(text)
	return number, err == nil && number > 0 && strconv.Itoa(number) == text
}

func validName(name string) error {
	if err := fsq.ValidateHandle(name); err != nil {
		return err
	}
	if len(name) > maxNameBytes {
		return fmt.Errorf("team name exceeds %d bytes", maxNameBytes)
	}
	for _, reserved := range []string{"agents", "meta", "bridge", "extensions"} {
		if name == reserved {
			return fmt.Errorf("team name %q conflicts with AMQ namespace", reserved)
		}
	}
	return nil
}

func strictUTCTime(value string) (time.Time, error) {
	moment, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, err
	}
	if moment.UTC().Format(time.RFC3339) != value {
		return time.Time{}, errors.New("timestamp must be canonical UTC RFC3339")
	}
	return moment, nil
}

func plainText(value string, required bool) bool {
	return (!required || strings.TrimSpace(value) != "") && !strings.ContainsFunc(value, unicode.IsControl)
}

func cleanAbsolute(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && !strings.ContainsFunc(path, unicode.IsControl)
}

func openBaseRoot(path string) (*fsq.DeliveryRoot, error) {
	base, known := (route.Walker{}).ClassifyRootWithEvidence(path)
	if !known {
		return nil, fmt.Errorf("unknown AMQ base root %s", path)
	}
	if base != "" {
		return nil, fmt.Errorf("root %s must be a base root, not a session root under %s", path, base)
	}
	return openQueueRoot(path)
}

func openQueueRoot(path string) (*fsq.DeliveryRoot, error) {
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		return nil, err
	}
	return fsq.OpenDeliveryRoot(path, identity)
}

func openTeamChild(parent *fsq.DeliveryRoot, name string, create bool) (*fsq.DeliveryRoot, error) {
	_, err := parent.Lstat(name)
	missing := errors.Is(err, fs.ErrNotExist)
	if err != nil && !missing {
		return nil, err
	}
	var child *fsq.DeliveryRoot
	if missing && create {
		child, err = parent.OpenOrCreateDirectChild(name, 0o700)
		if errors.Is(err, fs.ErrExist) {
			child, err = parent.OpenDirectChild(name)
		}
	} else if !missing {
		child, err = parent.OpenDirectChild(name)
	} else {
		return nil, fs.ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	if err == nil && missing {
		if err := child.SyncDir("."); err != nil {
			_ = child.Close()
			return nil, err
		}
		if err := parent.SyncDir("."); err != nil {
			_ = child.Close()
			return nil, err
		}
	}
	return child, nil
}

// openTeamDirs pins every path component before reading files or creating locks.
func openTeamDirs(root *fsq.DeliveryRoot, create bool) (*fsq.DeliveryRoot, *fsq.DeliveryRoot, error) {
	extensions, err := openTeamChild(root, "extensions", create)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = extensions.Close() }()
	layer, err := openTeamChild(extensions, "amq-team", create)
	if err != nil {
		return nil, nil, err
	}
	teams, err := openTeamChild(layer, "teams", create)
	if err != nil {
		_ = layer.Close()
		return nil, nil, err
	}
	return layer, teams, nil
}

func withRecordsLock(teams *fsq.DeliveryRoot, fn func() error) error {
	file, err := teams.OpenLockFile(".", "lifecycle.lock", 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if err := lock.Lock(file); err != nil {
		return err
	}
	defer func() { _ = lock.Unlock(file) }()
	return fn()
}

// recordIntent says whether a write may reopen a closed record.
type recordIntent int

const (
	keepLifecycle  recordIntent = iota
	reopenDeclared              // a declaration whose session folder exists
	reopenRestored              // either origin; the session folder can still be in the archive
)

// writeRecord preserves every non-model difference and unreadable record.
// The layer lock closes creation and model-history update races.
func writeRecord(root *fsq.DeliveryRoot, record Record, outer ...*zapgate.Handle) error {
	return writeRecordIntent(root, record, keepLifecycle, outer...)
}

func writeRecordIntent(root *fsq.DeliveryRoot, record Record, intent recordIntent, outer ...*zapgate.Handle) error {
	reopen := intent != keepLifecycle
	if record.Origin == OriginDeclared && record.DeclarationFact == "" {
		record.DeclarationFact = launch.DeclaredFactPath
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	if len(data)+1 > maxRecordBytes {
		return errors.New("team record exceeds 256 KiB")
	}
	layer, teams, err := openTeamDirs(root, true)
	if err != nil {
		return err
	}
	defer func() { _ = layer.Close() }()
	defer func() { _ = teams.Close() }()
	writeRecords := func() (returnErr error) {
		marshal := func(value Record) ([]byte, error) {
			if err := value.validate(); err != nil {
				return nil, fmt.Errorf("invalid team record: %w", err)
			}
			if err := value.validateCurrentModels(); err != nil {
				return nil, fmt.Errorf("invalid team record: %w", err)
			}
			data, err := json.MarshalIndent(value, "", "  ")
			if err != nil {
				return nil, err
			}
			if len(data)+1 > maxRecordBytes {
				return nil, errors.New("team record exceeds 256 KiB")
			}
			return data, nil
		}
		stored, raw, readErr := readRecordRaw(teams, record.Name+".json")
		if readErr == nil && reopen {
			if stored.Name != record.Name {
				return fmt.Errorf("%w: file name does not match record name", ErrRecordUnreadable)
			}
			if stored.Origin != OriginDeclared && intent != reopenRestored {
				return launchedOpenError(stored)
			}
			record = stored
			record.State, record.ClosedUTC = "open", ""
		}
		if readErr == nil && stored.Origin != record.Origin {
			// SHORTCUT: launch never adopts a declared team. Add an explicit
			// adopt transition (handle map + history carry-over) only when a
			// real fleet needs it.
			return fmt.Errorf("%w: team record origin is immutable", ErrRecordExists)
		}
		if readErr != nil && !errors.Is(readErr, fs.ErrNotExist) {
			return fmt.Errorf("read team record %s: %w", record.Name, readErr)
		}
		// An identical replay writes no record but still republishes both
		// launch blockers below, so it repairs a missing fact or reservation.
		var finalData []byte
		var err error
		manifest := false
		switch {
		case readErr == nil && reopen:
			if stored.State == "closed" {
				if err := record.validate(); err != nil {
					return fmt.Errorf("invalid team record: %w", err)
				}
				if err := record.validateCurrentModels(); err != nil {
					return fmt.Errorf("invalid team record: %w", err)
				}
				var document map[string]json.RawMessage
				if err := json.Unmarshal(raw, &document); err != nil {
					return err
				}
				for key := range document {
					if strings.EqualFold(key, "state") || strings.EqualFold(key, "closed_utc") {
						delete(document, key)
					}
				}
				document["state"] = json.RawMessage(`"open"`)
				finalData, err = json.MarshalIndent(document, "", "  ")
				if err == nil && len(finalData)+1 > maxRecordBytes {
					err = errors.New("team record exceeds 256 KiB")
				}
				if err == nil {
					var published Record
					published, err = decodeRecord(append(finalData, '\n'))
					if err == nil && !recordsEqual(published, record) {
						err = errors.New("reopen would change fields other than state and closure time")
					}
				}
				if err != nil {
					return fmt.Errorf("invalid team record: %w", err)
				}
			}
		case readErr == nil && record.State == "closed":
			if !recordsEqual(stored, record) {
				if stored.State != "open" {
					return fmt.Errorf("%w: closed record is preserved", ErrRecordExists)
				}
				reopened := record
				reopened.State, reopened.ClosedUTC = "open", ""
				if !recordsEqual(stored, reopened) {
					return fmt.Errorf("%w: close changes only the record lifecycle", ErrRecordExists)
				}
				finalData, err = marshal(record)
			}
		case readErr == nil:
			var updated Record
			updated, err = mergeModelChanges(stored, record, modelHistoryClock())
			if err == nil && !recordsEqual(stored, updated) {
				finalData, err = marshal(updated)
			}
		default:
			for _, seat := range record.seats() {
				if len(seat.Models) > 0 {
					return errors.New("invalid team record: model history is owned by internal/team")
				}
			}
			record.initModelHistory()
			manifest = true
			finalData, err = marshal(record)
		}
		if err != nil {
			return err
		}
		if record.Origin == OriginDeclared {
			var locked *declaredSessionLease
			var err error
			if record.State == "open" {
				locked, err = lockDeclaredLaunch(root, record.Session, outer...)
			} else {
				locked, err = acquireDeclaredSessionLease(root, record.Session, outer...)
			}
			if errors.Is(err, fs.ErrNotExist) && (record.State == "closed" || intent == reopenRestored) {
				locked, err = nil, nil
			}
			if err != nil {
				return err
			}
			if locked != nil {
				defer func() { returnErr = errors.Join(returnErr, locked.close()) }()
			}
			if err := launch.WriteDeclaredReservation(root, record.Session); err != nil {
				return err
			}
			if locked != nil {
				if err := launch.WriteDeclaredFact(locked.root, locked.lease, record.Session); err != nil {
					return err
				}
			}
		}
		if finalData == nil {
			return nil
		}
		if manifest {
			if err := writeManifest(layer); err != nil {
				return err
			}
		}
		_, err = teams.WriteFileAtomic(".", record.Name+".json", append(finalData, '\n'), 0o600)
		return err
	}
	if record.Origin == OriginDeclared {
		return launch.WithSessionCreationLock(root, record.Session, func() error {
			return withRecordsLock(teams, writeRecords)
		})
	}
	return withRecordsLock(teams, writeRecords)
}

func recordsEqual(a, b Record) bool {
	left, leftErr := json.Marshal(a)
	right, rightErr := json.Marshal(b)
	return leftErr == nil && rightErr == nil && bytes.Equal(left, right)
}

func writeManifest(root *fsq.DeliveryRoot) error {
	manifest := map[string]any{"schema_version": 1, "layer": "amq-team", "version": "1", "owns": []string{teamsDir + "/*.json"}}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	_, err = root.WriteFileAtomic(".", "manifest.json", append(data, '\n'), 0o600)
	return err
}
