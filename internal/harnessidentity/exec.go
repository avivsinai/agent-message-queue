package harnessidentity

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// ExecRecord is the identity coop exec ran under when it became Harness.
type ExecRecord struct {
	Schema  int            `json:"schema"`
	Harness string         `json:"harness"`
	Holder  HolderIdentity `json:"holder"`
	// StartUnix is the process start in whole seconds since the epoch.
	StartUnix  int64  `json:"start_unix"`
	Root       string `json:"root"`
	BaseRoot   string `json:"base_root"`
	Session    string `json:"session,omitempty"`
	Me         string `json:"me"`
	RootID     string `json:"root_id"`
	BaseRootID string `json:"base_root_id"`
}

// ExecEntry is one recorded process with the time its record was written.
type ExecEntry struct {
	Record     ExecRecord
	RecordedAt time.Time
	// Current is true when the handle's current marker names this process.
	Current bool
}

// ExecCurrentRoot selects current markers for exact root and handle identities.
type ExecCurrentRoot struct {
	Root    string
	RootID  string
	Handles []string
}

// ExecCurrentRootSelectors selects each authorized spelling of one physical
// root. AlternateRoots preserves the spelling a caller received, while the
// resolved path covers a ticket or another canonical reader. RootID keeps
// every selector bound to the same directory.
func ExecCurrentRootSelectors(root, rootID string, handles []string, alternateRoots ...string) []ExecCurrentRoot {
	spellings := make([]string, 0, len(alternateRoots)+2)
	add := func(path string) {
		if path == "" {
			return
		}
		path = filepath.Clean(path)
		for _, existing := range spellings {
			if existing == path {
				return
			}
		}
		spellings = append(spellings, path)
	}
	add(root)
	for _, path := range alternateRoots {
		add(path)
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		if absolute, err := filepath.Abs(resolved); err == nil {
			add(absolute)
		}
	}
	selectors := make([]ExecCurrentRoot, 0, len(spellings))
	for _, path := range spellings {
		selectors = append(selectors, ExecCurrentRoot{Root: path, RootID: rootID, Handles: handles})
	}
	return selectors
}

// ExecReadError identifies the kind of exec-store file that could not be read.
// Other readable entries remain available to the caller.
type ExecReadError struct {
	Kind string
	err  error
}

func (e *ExecReadError) Error() string { return "exec store " + e.Kind + " unreadable" }
func (e *ExecReadError) Unwrap() error { return e.err }

var execLayout = storeLayout{
	name:              "exec-records",
	subdirs:           []string{"records", "current"},
	maxBytes:          defaultMaxBytes,
	checkParentOnOpen: true,
}

type execCurrentRecord struct {
	Schema  int    `json:"schema"`
	Process string `json:"process"`
}

// ExecPublish durably records r, then makes it the current process of its
// (root identity, handle), under the store lock so the record and its current
// marker change together.
func ExecPublish(r ExecRecord) error {
	r.Schema = storeSchema
	if err := r.check(); err != nil {
		return err
	}
	dir, err := openStoreDir(execLayout, true)
	if err != nil {
		return err
	}
	procKey := execProcessKey(r)
	curKey := currentMarkerKey(r.Root, r.RootID, r.Me)
	return lock.WithExclusiveFileLock(filepath.Join(dir, ".lock"), func() error {
		if err := syncStoreDirs(dir, nil, true); err != nil {
			return err
		}
		if err := writeStrictJSON(dir, execLayout.name, filepath.Join("records", procKey+".json"), r, "record the exec identity"); err != nil {
			return err
		}
		return writeStrictJSON(dir, execLayout.name, filepath.Join("current", curKey+".json"), execCurrentRecord{Schema: storeSchema, Process: procKey}, "record the current exec identity")
	})
}

// ExecList returns every valid record in the store. It never creates the store;
// a missing store lists nothing, and a damaged record is skipped.
func ExecList() ([]ExecEntry, error) { return execList(false) }

// ExecListStrict is ExecList that fails on a damaged record, for a caller
// that must not miss a process the record may name.
func ExecListStrict() ([]ExecEntry, error) { return execList(true) }

func execList(strict bool) ([]ExecEntry, error) {
	dir, err := openStoreDir(execLayout, false)
	if err != nil || dir == "" {
		return nil, err
	}
	names, err := os.ReadDir(filepath.Join(dir, "records"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []ExecEntry
	for _, name := range names {
		key, ok := strings.CutSuffix(name.Name(), ".json")
		if !ok {
			continue
		}
		entry, err := readExecEntryStrict(dir, key)
		if err != nil {
			if strict && !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("an exec record cannot be read: %w", err)
			}
			continue
		}
		var cur execCurrentRecord
		if err := readExecCurrent(dir, entry.Record, &cur); err == nil {
			entry.Current = cur.Process == key
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// ExecListCurrentFor reads only markers for the supplied roots and handles,
// then only the records those markers name. Unrelated roots are never opened.
// Current and legacy marker precedence stays identical to ExecList.
func ExecListCurrentFor(roots []ExecCurrentRoot) ([]ExecEntry, error) {
	if len(roots) == 0 {
		return nil, nil
	}
	dir, err := openStoreDir(execLayout, false)
	if err != nil || dir == "" {
		return nil, err
	}
	var markers []string
	for _, root := range roots {
		for _, handle := range root.Handles {
			markers = append(markers, currentMarkerKey(root.Root, root.RootID, handle), legacyCurrentMarkerKey(root.RootID, handle))
		}
	}
	return execListCurrent(dir, markers, func(record ExecRecord) bool { return execMatchesCurrentRoot(record, roots) })
}

// ExecListCurrentSameTree reads every current marker and returns the current
// records of handle whose root has the directory identity rootID under any
// spelling. An unreadable marker or record is an error, as in
// ExecListCurrentFor, because it can belong to handle.
func ExecListCurrentSameTree(rootID, handle string) ([]ExecEntry, error) {
	return execListEveryCurrent(execSameTree(rootID, handle))
}

// ExecCurrentScan is one read of every current marker and the records they
// name, taken on first use. A caller that inspects many seats shares one
// scan, so the store is read once.
type ExecCurrentScan struct {
	once    sync.Once
	entries []ExecEntry
	err     error
}

// SameTree is ExecListCurrentSameTree answered from the scan. A nil scan
// reads the store for this call.
func (s *ExecCurrentScan) SameTree(rootID, handle string) ([]ExecEntry, error) {
	if s == nil {
		return ExecListCurrentSameTree(rootID, handle)
	}
	s.once.Do(func() { s.entries, s.err = execListEveryCurrent(func(ExecRecord) bool { return true }) })
	match := execSameTree(rootID, handle)
	return slices.DeleteFunc(slices.Clone(s.entries), func(entry ExecEntry) bool { return !match(entry.Record) }), s.err
}

func execSameTree(rootID, handle string) func(ExecRecord) bool {
	return func(record ExecRecord) bool {
		return record.Me == handle && fsq.SamePersistedTreeIdentity(record.RootID, rootID)
	}
}

func execListEveryCurrent(match func(ExecRecord) bool) ([]ExecEntry, error) {
	dir, err := openStoreDir(execLayout, false)
	if err != nil || dir == "" {
		return nil, err
	}
	names, err := os.ReadDir(filepath.Join(dir, "current"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, &ExecReadError{Kind: "marker", err: err}
	}
	markers := make([]string, 0, len(names))
	for _, name := range names {
		if key, ok := strings.CutSuffix(name.Name(), ".json"); ok {
			markers = append(markers, key)
		}
	}
	return execListCurrent(dir, markers, match)
}

// execListCurrent reads the named current markers, then the records they
// name that match, and keeps each record its own current marker still names.
func execListCurrent(dir string, markers []string, match func(ExecRecord) bool) ([]ExecEntry, error) {
	candidates := make(map[string]bool)
	var readErr error
	rememberError := func(kind string, err error) {
		if readErr == nil {
			readErr = &ExecReadError{Kind: kind, err: err}
		}
	}
	readMarker := func(path string) {
		var cur execCurrentRecord
		if _, err := readStrictJSON(path, execLayout.maxBytes, nil, &cur); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				rememberError("marker", err)
			}
			return
		}
		if cur.Schema != storeSchema || !validExecProcessKey(cur.Process) {
			rememberError("marker", fmt.Errorf("invalid current exec marker"))
			return
		}
		candidates[cur.Process] = true
	}
	for _, marker := range markers {
		readMarker(filepath.Join(dir, "current", marker+".json"))
	}
	keys := make([]string, 0, len(candidates))
	for key := range candidates {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	entries := make([]ExecEntry, 0, len(keys))
	for _, key := range keys {
		entry, err := readExecEntryStrict(dir, key)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				rememberError("record", err)
			}
			continue
		}
		if !match(entry.Record) {
			continue
		}
		var cur execCurrentRecord
		if err := readExecCurrent(dir, entry.Record, &cur); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				rememberError("current", err)
			}
			continue
		}
		if cur.Process != key {
			continue
		}
		entry.Current = true
		entries = append(entries, entry)
	}
	return entries, readErr
}

func execMatchesCurrentRoot(record ExecRecord, roots []ExecCurrentRoot) bool {
	for _, root := range roots {
		if fsq.PersistedTreeKey(record.Root, record.RootID) != fsq.PersistedTreeKey(root.Root, root.RootID) {
			continue
		}
		for _, handle := range root.Handles {
			if record.Me == handle {
				return true
			}
		}
	}
	return false
}

func readExecEntryStrict(dir, key string) (ExecEntry, error) {
	var r ExecRecord
	path := filepath.Join(dir, "records", key+".json")
	info, err := readStrictJSON(path, execLayout.maxBytes, nil, &r)
	if err != nil {
		return ExecEntry{}, err
	}
	if err := r.check(); err != nil {
		return ExecEntry{}, fmt.Errorf("%s: %w", path, err)
	}
	if execProcessKey(r) != key {
		return ExecEntry{}, fmt.Errorf("exec record %s does not match its process key", path)
	}
	return ExecEntry{Record: r, RecordedAt: info.ModTime()}, nil
}

func validExecProcessKey(key string) bool {
	raw, err := hex.DecodeString(key)
	return err == nil && len(raw) == 16 && key == strings.ToLower(key)
}

func (r ExecRecord) check() error {
	switch {
	case r.Schema != storeSchema:
		return fmt.Errorf("unknown schema %d", r.Schema)
	case strings.TrimSpace(r.Harness) == "":
		return errors.New("the harness is required")
	case r.Holder.PID <= 0 || r.Holder.ProcessStart == "" || r.StartUnix <= 0:
		return errors.New("the process identity is required")
	case !filepath.IsAbs(r.Root) || !filepath.IsAbs(r.BaseRoot):
		return errors.New("both roots must be absolute")
	case strings.TrimSpace(r.Me) == "" || strings.TrimSpace(r.RootID) == "" || strings.TrimSpace(r.BaseRootID) == "":
		return errors.New("the handle and both root identity tokens are required")
	}
	return nil
}

// execProcessKey names one process by its pid, start, and boot.
func execProcessKey(r ExecRecord) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s\x00%s", r.Holder.PID, r.Holder.ProcessStart, r.Holder.BootID)))
	return hex.EncodeToString(sum[:16])
}

// LookupProcess reads the record of one exact process. It reports whether the
// process has a record; Current tells whether the handle's marker still names
// it, which a later launch of the same handle ends. A record whose marker
// cannot be read is returned with the error.
func LookupProcess(holder HolderIdentity) (ExecEntry, bool, error) {
	dir, err := openStoreDir(execLayout, false)
	if err != nil || dir == "" {
		return ExecEntry{}, false, err
	}
	key := execProcessKey(ExecRecord{Holder: holder})
	entry, err := readExecEntryStrict(dir, key)
	if errors.Is(err, os.ErrNotExist) {
		return ExecEntry{}, false, nil
	}
	if err != nil {
		return ExecEntry{}, false, err
	}
	var current execCurrentRecord
	if err := readExecCurrent(dir, entry.Record, &current); err != nil && !errors.Is(err, os.ErrNotExist) {
		return entry, true, err
	}
	entry.Current = current.Process == key
	return entry, true, nil
}

// readExecCurrent reads the current-process record of r's handle, or the one
// an earlier AMQ named by the raw root token while no record has the new name.
func readExecCurrent(dir string, r ExecRecord, cur *execCurrentRecord) error {
	_, err := readStrictJSON(filepath.Join(dir, "current", currentMarkerKey(r.Root, r.RootID, r.Me)+".json"), execLayout.maxBytes, nil, cur)
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err = readStrictJSON(filepath.Join(dir, "current", legacyCurrentMarkerKey(r.RootID, r.Me)+".json"), execLayout.maxBytes, nil, cur)
	return err
}
