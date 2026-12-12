// Package zapgate implements the zap slot admission gate. A registered AMQ
// root carries meta/zap-binding. Every mutating AMQ command takes shared
// admission on the slot's admission lock before its first effect. Pause
// takes the exclusive lock; resume reopens the gate.
//
// The package imports only lock and fsq (bus layer).
package zapgate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapfence"
)

const (
	MarkerName        = "zap-binding"
	GateName          = "gate"
	AdmissionLockName = "admission.lock"
	ControlLockName   = "control.lock"
	WritersLockName   = "zap-writers.lock"
	RegisterLockName  = "zap-register.lock"

	StateOpen    = "open"
	StateClosing = "closing"
	StateClosed  = "closed"

	ReasonManualPause   = "manual-pause"
	ReasonTransferFence = "transfer-fence"
	ReasonSurrendered   = "surrendered"
	ReasonRecovery      = "recovery"
)

// Errors.
var (
	ErrClosed        = fmt.Errorf("zapgate: gate closed")
	ErrAlreadyBound  = fmt.Errorf("zapgate: root already has a binding")
	ErrNotBound      = fmt.Errorf("zapgate: root has no binding")
	ErrUnsupportedOS = fmt.Errorf("zapgate: slot operations are not supported on %s", runtime.GOOS)
)

// BindingCopiedError is a typed BINDING_COPIED refusal with remedy.
type BindingCopiedError struct {
	Root string
}

func (e *BindingCopiedError) Error() string {
	return fmt.Sprintf("BINDING_COPIED: %s is a copy of a registered slot; delete %s/meta/zap-binding to use it unregistered", e.Root, e.Root)
}

// Marker is the host-local binding record under meta/zap-binding.
type Marker struct {
	Env         string `json:"env"`
	Incarnation string `json:"incarnation"`
	Control     string `json:"control"`
	RootPath    string `json:"root_path"`  // canonical root path (EvalSymlinks)
	RootToken   string `json:"root_token"` // fsq.StableTreeIdentity token
}

// Gate is the C/gate record.
type Gate struct {
	State       string `json:"state"`
	Reason      string `json:"reason"`
	Generation  uint64 `json:"generation"`
	Env         string `json:"env,omitempty"`
	Incarnation string `json:"incarnation,omitempty"`
}

// Refusal is a typed gate refusal. Error() prints the one-line exit-6 form.
type Refusal struct {
	Root   string
	State  string
	Reason string
	Remedy string
}

func (r *Refusal) Error() string {
	return fmt.Sprintf("ZAP_GATE_CLOSED: %s gate %s/%s; %s", r.Root, r.State, r.Reason, r.Remedy)
}

func remedyFor(reason, base string) string {
	if reason == ReasonManualPause {
		return "run amq-zap resume --root " + base
	}
	return "see amq-zap status --root " + base
}

// BindingPath returns the marker path inside a root.
func BindingPath(root string) string {
	return filepath.Join(root, "meta", MarkerName)
}

// FamilyBase returns the family base B for root R.
//
// B is R/.. only when ALL of:
//   - R/../meta/config.json is a file (R/.. is an AMQ root);
//   - R/../agents is a directory;
//   - R's name passes the session-child classifier (lowercase handle charset,
//     not a base-owned directory).
//
// Otherwise B is R. The returned path is resolved with EvalSymlinks so
// callers can safely use filepath.Join on it.
func FamilyBase(root string) string {
	parent := root + "/.."
	// R/.. must be an AMQ root.
	if info, err := os.Stat(parent + "/meta/config.json"); err != nil || info.IsDir() {
		return root
	}
	// R/../agents must be a directory.
	if info, err := os.Stat(parent + "/agents"); err != nil || !info.IsDir() {
		return root
	}
	// R's name must pass the session-child classifier.
	name := filepath.Base(root)
	if !isSessionChildName(name) {
		return root
	}
	// Resolve the parent so the result never contains "..".
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return root
	}
	return resolved
}

// isSessionChildName reports whether name is a valid session-child directory
// name: lowercase handle charset (a-z, 0-9, -, _), not a base-owned directory.
func isSessionChildName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	// Base-owned directories are never session children.
	switch name {
	case "agents", "meta", "bridge", "extensions":
		return false
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

// LoadMarker reads meta/zap-binding. present is false when no marker exists.
func LoadMarker(root string) (m Marker, present bool, err error) {
	data, err := os.ReadFile(BindingPath(root))
	if err != nil {
		if os.IsNotExist(err) {
			return Marker{}, false, nil
		}
		return Marker{}, false, err
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return Marker{}, false, fmt.Errorf("zapgate: unreadable marker: %w", err)
	}
	return m, true, nil
}

// VerifyBinding checks the marker's canonical path and tree identity token
// against the live root. Returns *BindingCopiedError on mismatch.
func VerifyBinding(root string, m Marker) error {
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	// Path match first (P0-2): a same-filesystem mv reads as a copy.
	if canonical != m.RootPath {
		return &BindingCopiedError{Root: root}
	}
	// Then compare the persisted tree identity token.
	live, err := fsq.StableTreeIdentity(root)
	if err != nil {
		return err
	}
	if !fsq.SamePersistedTreeIdentity(m.RootToken, live) {
		return &BindingCopiedError{Root: root}
	}
	return nil
}

// Handle is one admission. Release drops the shared lock. A Handle is
// single-use: pass it to nested work; never read the gate again.
// One owner releases it; callees never do.
type Handle struct {
	lockFile    *os.File
	root        string
	base        string
	env         string
	incarnation string
	released    bool
}

// Root returns the root this handle admitted.
func (h *Handle) Root() string { return h.root }

// Env returns the env id from the marker, for cross-env ordering.
func (h *Handle) Env() string { return h.env }

// Release drops the shared admission lock. It is idempotent and nil-safe.
func (h *Handle) Release() {
	if h == nil || h.released {
		return
	}
	h.released = true
	if h.lockFile != nil {
		_ = lock.Unlock(h.lockFile)
		_ = h.lockFile.Close()
		h.lockFile = nil
	}
	if h.base != "" {
		zapfence.Drop(h.base)
	}
}

// Admit takes shared admission on root's slot. It resolves the family base
// B for root, loads B/meta/zap-binding. An unregistered base returns a
// Handle with no lock file (Release is a no-op). A registered base whose
// marker does not match its directory refuses *BindingCopiedError. A closing
// or closed gate refuses with a *Refusal.
func Admit(root string) (*Handle, error) {
	base := FamilyBase(root)
	m, present, err := LoadMarker(base)
	if err != nil {
		if os.IsNotExist(err) {
			return &Handle{root: root}, nil
		}
		return nil, fmt.Errorf("zapgate: stat binding: %w", err)
	}
	if !present {
		return &Handle{root: root}, nil
	}
	if err := VerifyBinding(base, m); err != nil {
		return nil, err
	}
	return admitWithMarker(root, base, m)
}

func admitWithMarker(root, base string, m Marker) (*Handle, error) {
	// P1-2: pre-read the gate before taking LOCK_SH. A closing or closed
	// gate refuses immediately without holding the shared lock, preventing
	// starvation of a waiting LOCK_EX (pause).
	g, err := ReadGate(m.Control)
	if err != nil {
		return nil, err
	}
	if g.State != StateOpen {
		return nil, &Refusal{Root: root, State: g.State, Reason: g.Reason, Remedy: remedyFor(g.Reason, root)}
	}
	// P1-4: control must be absolute.
	if !filepath.IsAbs(m.Control) {
		return nil, fmt.Errorf("zapgate: marker control path is not absolute: %s", m.Control)
	}
	lockPath := filepath.Join(m.Control, AdmissionLockName)
	// No O_CREATE: slot add already created the lock file.
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("zapgate: open admission lock: %w", err)
	}
	if err := lock.LockShared(f); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("zapgate: take shared admission: %w", err)
	}
	// Re-read under LOCK_SH (the authoritative check).
	g, err = ReadGate(m.Control)
	if err != nil {
		_ = lock.Unlock(f)
		_ = f.Close()
		return nil, err
	}
	if g.State != StateOpen {
		_ = lock.Unlock(f)
		_ = f.Close()
		return nil, &Refusal{Root: root, State: g.State, Reason: g.Reason, Remedy: remedyFor(g.Reason, root)}
	}
	zapfence.Hold(base)
	return &Handle{lockFile: f, root: root, base: base, env: m.Env, incarnation: m.Incarnation}, nil
}

// ReadGate reads C/gate.
func ReadGate(control string) (Gate, error) {
	data, err := os.ReadFile(filepath.Join(control, GateName))
	if err != nil {
		return Gate{}, fmt.Errorf("zapgate: read gate: %w", err)
	}
	var g Gate
	if err := json.Unmarshal(data, &g); err != nil {
		return Gate{}, fmt.Errorf("zapgate: unreadable gate: %w", err)
	}
	return g, nil
}

// WriteGate atomically replaces C/gate.
func WriteGate(control string, g Gate) error {
	data, err := json.Marshal(g)
	if err != nil {
		return err
	}
	_, err = fsq.WriteFileAtomicFollowLinks(control, GateName, data, 0o600)
	return err
}

// Pause writes {closing, manual-pause}, takes LOCK_EX, then writes
// {closed, manual-pause}. It refuses to overwrite a non-manual-pause reason.
func Pause(root string) error {
	base := FamilyBase(root)
	m, present, err := LoadMarker(base)
	if err != nil {
		return err
	}
	if !present {
		return ErrNotBound
	}
	if err := VerifyBinding(base, m); err != nil {
		return err
	}
	// Gate transitions run under C/control.lock.
	return lock.WithExclusiveFileLock(filepath.Join(m.Control, ControlLockName), func() error {
		return pauseLocked(base, m)
	})
}

// pauseLocked is the body of Pause, called under C/control.lock.
func pauseLocked(base string, m Marker) error {
	g, err := ReadGate(m.Control)
	if err != nil {
		return err
	}
	// Never overwrite a non-manual-pause reason.
	if g.State != StateOpen && g.Reason != ReasonManualPause {
		return &Refusal{Root: base, State: g.State, Reason: g.Reason, Remedy: "pause only closes an open or manual-pause gate"}
	}
	if g.State == StateClosed && g.Reason == ReasonManualPause {
		return nil // idempotent
	}
	// Take LOCK_EX non-blocking on the family writer lock FIRST.
	// If the try fails, refuse WRITERS_ACTIVE and change nothing.
	writerLockPath := filepath.Join(base, "meta", WritersLockName)
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		return err
	}
	wf, err := os.OpenFile(writerLockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("zapgate: open writer lock: %w", err)
	}
	ok, err := lock.TryLock(wf)
	if err != nil || !ok {
		_ = wf.Close()
		return &WritersActiveError{Root: base}
	}
	defer func() {
		_ = lock.Unlock(wf)
		_ = wf.Close()
	}()
	// Now write closing.
	if g.State != StateClosing {
		g.State = StateClosing
		g.Reason = ReasonManualPause
		g.Generation++
		if err := WriteGate(m.Control, g); err != nil {
			return err
		}
	}
	return lock.WithExclusiveFileLock(filepath.Join(m.Control, AdmissionLockName), func() error {
		g.State = StateClosed
		return WriteGate(m.Control, g)
	})
}

// Resume reopens a manual-pause gate. Other reasons refuse.
func Resume(root string) error {
	base := FamilyBase(root)
	m, present, err := LoadMarker(base)
	if err != nil {
		return err
	}
	if !present {
		return ErrNotBound
	}
	if err := VerifyBinding(base, m); err != nil {
		return err
	}
	// Gate transitions run under C/control.lock.
	return lock.WithExclusiveFileLock(filepath.Join(m.Control, ControlLockName), func() error {
		return resumeLocked(base, m)
	})
}

// resumeLocked is the body of Resume, called under C/control.lock.
func resumeLocked(root string, m Marker) error {
	return lock.WithExclusiveFileLock(filepath.Join(m.Control, AdmissionLockName), func() error {
		g, err := ReadGate(m.Control)
		if err != nil {
			return err
		}
		if g.State == StateOpen {
			return nil
		}
		if g.Reason != ReasonManualPause {
			return &Refusal{Root: root, State: g.State, Reason: g.Reason, Remedy: "resume only opens a manual-pause gate"}
		}
		g.State = StateOpen
		g.Reason = ""
		g.Generation++
		return WriteGate(m.Control, g)
	})
}

// Status reads the gate through root's binding.
func Status(root string) (Gate, Marker, error) {
	base := FamilyBase(root)
	m, present, err := LoadMarker(base)
	if err != nil {
		return Gate{}, Marker{}, err
	}
	if !present {
		return Gate{}, Marker{}, ErrNotBound
	}
	if err := VerifyBinding(base, m); err != nil {
		return Gate{}, Marker{}, err
	}
	g, err := ReadGate(m.Control)
	return g, m, err
}

// SlotAdd registers the family base B of root as a new slot under control C.
// It refuses if B or C already carries a binding, or if C/gate already exists.
// It writes the binding marker only at B; children created later inherit the
// slot through FamilyBase without stamping.
func SlotAdd(root, control, env, incarnation string) error {
	if runtime.GOOS == "windows" {
		return ErrUnsupportedOS
	}
	if env == "" || incarnation == "" {
		return fmt.Errorf("zapgate: env and incarnation are required")
	}
	base := FamilyBase(root)
	if err := os.MkdirAll(control, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		return err
	}
	// Serialize registration on the register lock, then gate transitions
	// under control.lock.
	return lock.WithExclusiveFileLock(filepath.Join(base, "meta", RegisterLockName), func() error {
		return lock.WithExclusiveFileLock(filepath.Join(control, ControlLockName), func() error {
			return slotAddLocked(base, control, env, incarnation)
		})
	})
}

// slotAddLocked is the body of SlotAdd, called under the register lock
// and C/control.lock.
func slotAddLocked(base, control, env, incarnation string) error {
	// P1-4: store control as absolute canonical path.
	absControl, err := filepath.Abs(control)
	if err != nil {
		return fmt.Errorf("zapgate: resolve control path: %w", err)
	}
	canonical, err := filepath.EvalSymlinks(absControl)
	if err != nil {
		// Directory may not exist yet; create it first, then canonicalize.
		if os.IsNotExist(err) {
			if err := os.MkdirAll(absControl, 0o700); err != nil {
				return err
			}
			canonical, err = filepath.EvalSymlinks(absControl)
			if err != nil {
				return fmt.Errorf("zapgate: canonicalize control path: %w", err)
			}
		} else {
			return fmt.Errorf("zapgate: canonicalize control path: %w", err)
		}
	}
	absControl = canonical

	// Check B for an existing marker. Canonicalize to an absolute path so
	// a relative --root never stores a relative root_path.
	absBase, err := filepath.Abs(base)
	if err != nil {
		return fmt.Errorf("zapgate: resolve base path: %w", err)
	}
	canonicalRoot, err := filepath.EvalSymlinks(absBase)
	if err != nil {
		return fmt.Errorf("zapgate: canonicalize root: %w", err)
	}
	if _, present, err := LoadMarker(base); err != nil {
		return err
	} else if present {
		return ErrAlreadyBound
	}

	// Check that C/gate does not already exist.
	if _, err := os.Stat(filepath.Join(absControl, GateName)); err == nil {
		return fmt.Errorf("zapgate: control directory already has a gate: %s", absControl)
	} else if !os.IsNotExist(err) {
		return err
	}

	// Refuse if a writer lease is held in any family root.
	if activeRoot, err := TryWritersActive(base); err != nil {
		return err
	} else if activeRoot != "" {
		return &WritersActiveError{Root: activeRoot}
	}

	// All checks pass. Write gate and marker atomically.
	if err := os.MkdirAll(absControl, 0o700); err != nil {
		return err
	}
	gateWritten := false

	// Write gate under admission lock.
	if err := lock.WithExclusiveFileLock(filepath.Join(absControl, AdmissionLockName), func() error {
		return WriteGate(absControl, Gate{State: StateOpen, Reason: "", Generation: 0})
	}); err != nil {
		return err
	}
	gateWritten = true

	// Write marker at B only.
	rootToken, err := fsq.StableTreeIdentity(base)
	if err != nil {
		slotAddRollback(absControl, gateWritten, nil)
		return err
	}
	m := Marker{Env: env, Incarnation: incarnation, Control: absControl, RootPath: canonicalRoot, RootToken: rootToken}
	if err := writeMarker(base, m); err != nil {
		slotAddRollback(absControl, gateWritten, nil)
		return err
	}
	return nil
}

// slotAddRollback removes the gate and every written child marker.
func slotAddRollback(control string, gateWritten bool, markers []string) {
	for _, p := range markers {
		_ = os.Remove(p)
	}
	if gateWritten {
		_ = os.Remove(filepath.Join(control, GateName))
	}
}

func writeMarker(root string, m Marker) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = fsq.WriteFileAtomicFollowLinks(filepath.Join(root, "meta"), MarkerName, data, 0o600)
	return err
}

// directChildRoots returns every direct child of root that is a directory
// (not a symlink) with agents/. This matches the classifySessionChild
// predicate: any direct directory with agents/ is an AMQ child root.
func directChildRoots(root string) ([]string, error) {
	var out []string
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		// Skip symlinks.
		if e.Type()&os.ModeSymlink != 0 {
			continue
		}
		child := filepath.Join(root, e.Name())
		if info, err := os.Lstat(filepath.Join(child, "agents")); err == nil && info.IsDir() {
			out = append(out, child)
		}
	}
	sort.Strings(out)
	return out, nil
}

// TryWritersActive checks whether any family root has a held writer lease
// (LOCK_SH on zap-writers.lock). Returns the first root with an active
// writer, or "" if none. Used by pause and slot add to refuse WRITERS_ACTIVE.
func TryWritersActive(root string) (activeRoot string, err error) {
	roots := []string{root}
	children, err := directChildRoots(root)
	if err != nil {
		return "", err
	}
	roots = append(roots, children...)
	for _, r := range roots {
		lockPath := filepath.Join(r, "meta", WritersLockName)
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			continue
		}
		// Try LOCK_EX non-blocking. If it fails, a writer holds LOCK_SH.
		ok, err := lock.TryLock(f)
		if err != nil {
			_ = f.Close()
			continue
		}
		if !ok {
			_ = f.Close()
			return r, nil
		}
		_ = lock.Unlock(f)
		_ = f.Close()
	}
	return "", nil
}

// WritersActiveError is a typed WRITERS_ACTIVE refusal.
type WritersActiveError struct {
	Root string
	Name string // hint: which companion holds the lease
}

func (e *WritersActiveError) Error() string {
	if e.Name != "" {
		return fmt.Sprintf("WRITERS_ACTIVE: %s; stop %s", e.Root, e.Name)
	}
	return fmt.Sprintf("WRITERS_ACTIVE: %s; stop the companion serving this root", e.Root)
}

// WriterLease holds a shared lock on zap-writers.lock for the process
// lifetime. A long-running companion takes one lease per root it serves.
type WriterLease struct {
	file *os.File
	root string
}

// Root returns the root this lease covers.
func (l *WriterLease) Root() string { return l.root }

// Release drops the writer lease. It is idempotent and nil-safe.
func (l *WriterLease) Release() {
	if l == nil || l.file == nil {
		return
	}
	_ = lock.Unlock(l.file)
	_ = l.file.Close()
	l.file = nil
}

// AcquireWriterLease takes LOCK_SH on <root>/meta/zap-writers.lock and
// checks the gate. An unregistered root returns a lease with no file
// (Release is a no-op). A registered root whose gate is not open returns
// a *Refusal. The lease is held for the process lifetime; the companion
// does no per-unit gate check in the roots it leases.
func AcquireWriterLease(root string) (*WriterLease, error) {
	base := FamilyBase(root)
	// Always take the writer lock, registered or not. A companion that
	// starts before slot add must be visible to a later pause.
	lockPath := filepath.Join(base, "meta", WritersLockName)
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("zapgate: open writer lease: %w", err)
	}
	if err := lock.LockShared(f); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("zapgate: take writer lease: %w", err)
	}
	m, present, err := LoadMarker(base)
	if err != nil {
		_ = lock.Unlock(f)
		_ = f.Close()
		return nil, err
	}
	if !present {
		// Unregistered: the lease is held but no gate check is needed.
		return &WriterLease{file: f, root: root}, nil
	}
	if err := VerifyBinding(base, m); err != nil {
		_ = lock.Unlock(f)
		_ = f.Close()
		return nil, err
	}
	// Check the gate under the lease.
	g, err := ReadGate(m.Control)
	if err != nil {
		_ = lock.Unlock(f)
		_ = f.Close()
		return nil, err
	}
	if g.State != StateOpen {
		_ = lock.Unlock(f)
		_ = f.Close()
		return nil, &Refusal{Root: root, State: g.State, Reason: g.Reason, Remedy: remedyFor(g.Reason, root)}
	}
	// Hold the family base in zapfence.
	zapfence.Hold(base)
	return &WriterLease{file: f, root: root}, nil
}

// Incarnation returns the marker's incarnation id ("" if unregistered).
func (h *Handle) Incarnation() string { return h.incarnation }

// AdmitAll admits a set of roots in ascending env-id order. Unregistered
// roots are admitted without a lock. On the first refusal, every
// already-taken handle is released. The caller releases all returned
// handles.
func AdmitAll(roots ...string) ([]*Handle, error) {
	// Load markers and deduplicate by env.
	type entry struct {
		root string
		env  string
	}
	var entries []entry
	seen := map[string]bool{}
	for _, root := range roots {
		base := FamilyBase(root)
		m, present, err := LoadMarker(base)
		if err != nil {
			return nil, err
		}
		env := ""
		if present {
			// Verify binding BEFORE dedup: a copied root in the same env
			// must not skip the BINDING_COPIED check.
			if err := VerifyBinding(base, m); err != nil {
				return nil, err
			}
			env = m.Env
		}
		key := env
		if key == "" {
			key = root // unregistered roots are unique by path
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		entries = append(entries, entry{root: root, env: env})
	}
	// Sort by env (unregistered roots sort first, by path).
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].env != entries[j].env {
			return entries[i].env < entries[j].env
		}
		return entries[i].root < entries[j].root
	})
	var handles []*Handle
	for _, e := range entries {
		h, err := Admit(e.root)
		if err != nil {
			for _, prev := range handles {
				prev.Release()
			}
			return nil, err
		}
		handles = append(handles, h)
	}
	return handles, nil
}
