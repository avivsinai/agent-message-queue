// Package zapgate implements the zap slot admission gate. A registered AMQ
// root carries meta/zap-binding. A one-shot portable write takes shared
// admission on the slot's admission lock before its first effect. Pause
// takes the exclusive lock. Resume reopens the gate.
package zapgate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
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
	ErrMissingIdentity = fmt.Errorf("zapgate: env and incarnation are required")
	ErrNotFamilyBase   = fmt.Errorf("NOT_FAMILY_BASE")
	ErrClosed          = fmt.Errorf("zapgate: gate closed")
	ErrAlreadyBound    = fmt.Errorf("zapgate: root already has a binding")
	ErrControlBound    = fmt.Errorf("zapgate: control already has a gate")
	ErrNotBound        = fmt.Errorf("zapgate: root has no binding")
	errNotSeparate     = fmt.Errorf("UNSUPPORTED_STATE: keep the queue, control directory and archive separate")
	ErrUnsupportedOS   = fmt.Errorf("zapgate: slot operations are not supported on %s", runtime.GOOS)
)

// BindingCopiedError is a typed BINDING_COPIED refusal with remedy.
type BindingCopiedError struct {
	Root string
}

func (e *BindingCopiedError) Error() string {
	return fmt.Sprintf("BINDING_COPIED: %s is a copy of a registered slot; to use it unregistered, delete the binding file %s/meta/zap-binding", e.Root, e.Root)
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
	GrantHash   string `json:"grant_hash,omitempty"`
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

func remedyFor(reason, base, env string) string {
	if reason == ReasonRecovery && env != "" {
		return "run amq-zap reconcile " + env
	}
	if reason == ReasonManualPause {
		return "run amq-zap resume --root " + hookfile.ShellQuote(base)
	}
	return "see amq-zap status --root " + hookfile.ShellQuote(base)
}

// BindingPath returns the marker path inside a root.
func BindingPath(root string) string {
	return filepath.Join(root, "meta", MarkerName)
}

// FamilyBase uses the same physical family as the write fence.
func FamilyBase(root string) (string, error) { return zapfence.FamilyBase(root) }

// LoadMarker reads meta/zap-binding. present is false when no marker exists.
// A root that is not a folder is an error, never a root without a marker.
func LoadMarker(root string) (m Marker, present bool, err error) {
	data, err := os.ReadFile(BindingPath(root))
	if err != nil {
		if info, statErr := os.Stat(root); statErr == nil && !info.IsDir() {
			return Marker{}, false, fmt.Errorf("zapgate: %s is not a folder, so it cannot hold a queue; correct the path", hookfile.ShellQuote(root))
		}
		if os.IsNotExist(err) {
			return Marker{}, false, nil
		}
		return Marker{}, false, err
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return Marker{}, false, fmt.Errorf("zapgate: unreadable binding file %s: %w", hookfile.ShellQuote(BindingPath(root)), err)
	}
	return m, true, nil
}

// Resolve after anchoring relative paths because PWD can itself be an alias.
func canonical(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// VerifyBinding checks the marker's canonical path and tree identity token
// against the live root. Returns *BindingCopiedError on mismatch. Another
// spelling of the registered folder is no copy.
func VerifyBinding(root string, m Marker) error {
	resolved, err := canonical(root)
	if err != nil {
		return err
	}
	// Path match first: a same-filesystem mv reads as a copy.
	if resolved != m.RootPath && !sameFolder(resolved, m.RootPath) {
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

// sameFolder reports whether the registered path still names the folder at
// resolved, as another upper or lower case spelling can do on a volume that
// ignores case. A link at the registered path is no proof: it can lead to a
// folder that moved.
func sameFolder(resolved, registered string) bool {
	if physical, err := canonical(registered); err != nil || physical != registered {
		return false
	}
	a, err := os.Stat(resolved)
	if err != nil {
		return false
	}
	b, err := os.Stat(registered)
	return err == nil && os.SameFile(a, b)
}

// verifyAdmission is VerifyBinding for a writer. State outside the queue, such
// as the lifetime lock and the registry entry of amq-remote up, is named after
// the path text, so a second spelling of the folder would make a second one.
func verifyAdmission(base string, m Marker) error {
	if err := VerifyBinding(base, m); err != nil {
		return err
	}
	resolved, err := canonical(base)
	if err != nil {
		return err
	}
	if resolved != m.RootPath {
		return fmt.Errorf("BINDING_PATH: %s is the queue folder that is registered as %s; run the command again with the registered path",
			hookfile.ShellQuote(base), hookfile.ShellQuote(m.RootPath))
	}
	return nil
}

// Handle is one admission. Release drops the shared lock. A Handle is
// single-use: pass it to nested work; never read the gate again.
// One owner releases it; callees never do.
type Handle struct {
	lockFile    *os.File
	root        string
	base        *os.File
	env         string
	incarnation string
	released    bool
}

// Root returns the root this handle admitted.
func (h *Handle) Root() string { return h.root }

// Released reports whether this handle can no longer authorize nested work.
func (h *Handle) Released() bool { return h == nil || h.released }

// Env returns the env id from the marker, for cross-env ordering.
func (h *Handle) Env() string { return h.env }

// Release drops the shared admission lock. It is idempotent and nil-safe.
func (h *Handle) Release() {
	if h == nil || h.released {
		return
	}
	h.released = true
	if h.base != nil {
		zapfence.Drop(h.base)
	}
	if h.lockFile != nil {
		_ = lock.Unlock(h.lockFile)
		_ = h.lockFile.Close()
		h.lockFile = nil
	}

}

// Keep the original typed error available to every caller, including companions.
func classifyAdmission(err *error) {
	if *err != nil && exitcode.GetExitCode(*err) != exitcode.ExitActionRequired {
		*err = exitcode.WithExitCode(exitcode.ExitActionRequired, *err)
	}
}

// Admit takes shared admission on root's slot. It resolves the family base
// B for root, loads B/meta/zap-binding. An unregistered base returns a
// Handle with no lock file (Release is a no-op). A registered base whose
// marker does not match its directory refuses *BindingCopiedError. A closing
// or closed gate refuses with a *Refusal.
func Admit(root string) (*Handle, error) {
	return admit(root, func(g Gate) bool { return g.State == StateOpen })
}

// AdmitHostRepair is Admit for a repair that changes only files of this host.
// It also admits a queue that moved away. A return transfer takes the same
// lock exclusively to close the gate, so it changes nothing before Release.
func AdmitHostRepair(root string) (*Handle, error) {
	return admit(root, func(g Gate) bool {
		return g.State == StateOpen || g.State == StateClosed && g.Reason == ReasonSurrendered
	})
}

func admit(root string, admits func(Gate) bool) (_ *Handle, admissionErr error) {
	defer classifyAdmission(&admissionErr)
	base, err := FamilyBase(root)
	if err != nil {
		return nil, err
	}
	m, present, err := LoadMarker(base)
	if err != nil {
		return nil, err
	}
	if !present {
		return &Handle{root: root}, nil
	}
	if err := verifyAdmission(base, m); err != nil {
		return nil, err
	}
	return admitWithMarker(root, base, m, admits)
}

func admitWithMarker(root, base string, m Marker, admits func(Gate) bool) (*Handle, error) {
	// Pre-read the gate before taking LOCK_SH. A closing or closed
	// gate refuses immediately without holding the shared lock, preventing
	// starvation of a waiting LOCK_EX (pause).
	g, err := m.readGate()
	if err != nil {
		return nil, err
	}
	if !admits(g) {
		return nil, &Refusal{Root: root, State: g.State, Reason: g.Reason, Remedy: remedyFor(g.Reason, root, g.Env)}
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
	g, err = m.readGate()
	if err != nil {
		_ = lock.Unlock(f)
		_ = f.Close()
		return nil, err
	}
	if !admits(g) {
		_ = lock.Unlock(f)
		_ = f.Close()
		return nil, &Refusal{Root: root, State: g.State, Reason: g.Reason, Remedy: remedyFor(g.Reason, root, g.Env)}
	}
	pinned, err := holdBase(base, m)
	if err != nil {
		_ = lock.Unlock(f)
		_ = f.Close()
		return nil, err
	}
	return &Handle{lockFile: f, root: root, base: pinned, env: m.Env, incarnation: m.Incarnation}, nil
}

func (m Marker) readGate() (Gate, error) {
	if !filepath.IsAbs(m.Control) || m.Env == "" || m.Incarnation == "" {
		return Gate{}, fmt.Errorf("zapgate: incomplete slot identity")
	}
	g, err := ReadGate(m.Control)
	if err == nil && (g.Env != m.Env || g.Incarnation != m.Incarnation) {
		return Gate{}, fmt.Errorf("zapgate: gate does not match slot identity")
	}
	return g, err
}

// holdBase binds the registry entry to the verified directory, independent
// of future renames, working directory changes, or reuse of the path.
func holdBase(base string, m Marker) (*os.File, error) {
	f, err := os.Open(base)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil {
		var token string
		token, err = fsq.StableTreeIdentityInfo(info)
		if err == nil && !fsq.SamePersistedTreeIdentity(m.RootToken, token) {
			err = &BindingCopiedError{Root: base}
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	zapfence.Hold(f, info)
	return f, nil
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
	base, err := FamilyBase(root)
	if err != nil {
		return err
	}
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
		return pauseLocked(m)
	})
}

// pauseLocked is the body of Pause, called under C/control.lock. Its refusals
// name the registered path: amq-remote does not know its login service by a
// path in another upper or lower case.
func pauseLocked(m Marker) error {
	if err := requireNoStage(m); err != nil {
		return err
	}
	g, err := m.readGate()
	if err != nil {
		return err
	}
	// Never overwrite a non-manual-pause reason.
	if g.State != StateOpen && g.Reason != ReasonManualPause {
		return &Refusal{Root: m.RootPath, State: g.State, Reason: g.Reason, Remedy: "pause only closes an open or manual-pause gate"}
	}
	if g.State == StateClosed && g.Reason == ReasonManualPause {
		return nil // idempotent
	}
	return closeAdmission(m.RootPath, m, g, ReasonManualPause)
}

// FenceLocked drains admitted operations while the transaction owns
// control.lock. Only an exact, still-current gate may be fenced.
func FenceLocked(m Marker, expected Gate) error {
	g, now, err := Status(m.RootPath)
	if err != nil {
		return err
	}
	if now != m || g != expected {
		return ErrClosed
	}
	if err := requireNoStage(m); err != nil {
		return err
	}
	if (g.State != StateOpen || g.Reason != "") && (g.State != StateClosing || g.Reason != ReasonTransferFence) {
		return ErrClosed
	}
	return closeAdmission(m.RootPath, m, g, ReasonTransferFence)
}

func closeAdmission(base string, m Marker, g Gate, reason string) error {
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
		return writersActive(base)
	}
	defer func() {
		_ = lock.Unlock(wf)
		_ = wf.Close()
	}()
	// Now write closing.
	if g.State != StateClosing {
		if g.Generation == ^uint64(0) {
			return ErrClosed
		}
		g.State = StateClosing
		g.Reason = reason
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
	base, err := FamilyBase(root)
	if err != nil {
		return err
	}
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
	if err := requireNoStage(m); err != nil {
		return err
	}
	return lock.WithExclusiveFileLock(filepath.Join(m.Control, AdmissionLockName), func() error {
		g, err := m.readGate()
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
	base, err := FamilyBase(root)
	if err != nil {
		return Gate{}, Marker{}, err
	}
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
	g, err := m.readGate()
	return g, m, err
}

// CheckNewControl refuses a control folder and a queue that are inside one
// another, because such a queue can never be exported. Registration also holds
// the register lock of the queue, and its own write to a control folder that
// counts as a session of that queue would wait for that lock without end. The
// control folder can be missing. A queue with a binding keeps its control
// folder.
func CheckNewControl(root, control string) error {
	base, err := FamilyBase(root)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(BindingPath(base)); err == nil {
		return nil
	}
	if base, err = canonical(base); err != nil {
		return err
	}
	queue, err := os.Lstat(base)
	if err != nil {
		return err
	}
	existing, err := filepath.Abs(control)
	if err != nil {
		return err
	}
	missing := false
	for {
		if _, err := os.Lstat(existing); !os.IsNotExist(err) {
			break
		}
		existing, missing = filepath.Dir(existing), true
	}
	if existing, err = canonical(existing); err != nil {
		return err
	}
	err = CheckOutside(existing, queue)
	if err == nil && !missing {
		var info os.FileInfo
		if info, err = os.Lstat(existing); err == nil {
			err = CheckOutside(base, info)
		}
	}
	if errors.Is(err, errNotSeparate) {
		return fmt.Errorf("SLOT_INVALID: the control folder %s and the queue %s cannot be inside one another; choose a folder outside the queue for --control",
			hookfile.ShellQuote(control), hookfile.ShellQuote(base))
	}
	return err
}

// SlotAdd registers the family base B of root as a new slot under control C.
// It refuses if B or C already carries a binding, or if C/gate already exists.
// It writes the binding marker only at B; children created later inherit the
// slot through FamilyBase without stamping.
func SlotAdd(root, control, env, incarnation string) error {
	return SlotAddWithPublication(root, control, env, incarnation, nil)
}

// SlotPublication prepares durable slot state before the binding commit,
// then publishes its host-visible registration after that commit.
type SlotPublication struct {
	Prepare func(Marker) error
	Publish func(Marker) error
}

// SlotAddWithPublication runs both publication phases while the same
// control, idle-writer and registration locks are held. Prepare prevents a
// binding without its slot record; Publish completes the host registry.
func SlotAddWithPublication(root, control, env, incarnation string, publication *SlotPublication) error {
	if runtime.GOOS == "windows" {
		return ErrUnsupportedOS
	}
	if env == "" || incarnation == "" {
		return ErrMissingIdentity
	}
	base, err := FamilyBase(root)
	if err != nil {
		return err
	}
	if base != root {
		return fmt.Errorf("%w: %s is a session of %s", ErrNotFamilyBase, hookfile.ShellQuote(root), hookfile.ShellQuote(base))
	}
	if _, err := os.Lstat(BindingPath(base)); err == nil {
		return ErrAlreadyBound
	} else if !os.IsNotExist(err) {
		return err
	}
	if _, err := os.Lstat(filepath.Join(control, GateName)); err == nil {
		return ErrControlBound
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0700); err != nil {
		return err
	}
	if err := CheckNewControl(base, control); err != nil {
		return err
	}
	if err := os.MkdirAll(control, 0700); err != nil {
		return err
	}
	base, err = canonical(base)
	if err != nil {
		return err
	}
	control, err = canonical(control)
	if err != nil {
		return err
	}
	return lock.WithExclusiveFileLock(filepath.Join(control, ControlLockName), func() error {
		// Prepare can overwrite durable slot state. Recheck the gate under
		// this control's lock before permitting any publication callback.
		if _, err := os.Lstat(filepath.Join(control, GateName)); err == nil {
			if _, markerErr := os.Lstat(BindingPath(base)); markerErr == nil {
				return ErrAlreadyBound
			} else if !os.IsNotExist(markerErr) {
				return markerErr
			}
			return ErrControlBound
		} else if !os.IsNotExist(err) {
			return err
		}
		return withIdleWriters(base, func() error {
			return lock.WithExclusiveFileLock(filepath.Join(base, "meta", RegisterLockName), func() error {
				if _, err := os.Lstat(BindingPath(base)); err == nil {
					return ErrAlreadyBound
				} else if !os.IsNotExist(err) {
					return err
				}
				token, err := fsq.StableTreeIdentity(base)
				if err != nil {
					return err
				}
				m := Marker{Env: env, Incarnation: incarnation, Control: control, RootPath: base, RootToken: token}
				if publication != nil && publication.Prepare != nil {
					if err := publication.Prepare(m); err != nil {
						return err
					}
				}
				if err := publishSlot(m); err != nil {
					return err
				}
				if publication != nil && publication.Publish != nil {
					return publication.Publish(m)
				}
				return nil
			})
		})
	})
}

// publishSlot runs under control, writer and registration exclusion. The
// marker is the commit point. Keep the gate if its marker may be visible.
func publishSlot(m Marker) error {
	gatePath := filepath.Join(m.Control, GateName)
	if _, err := os.Lstat(gatePath); err == nil {
		return ErrControlBound
	} else if !os.IsNotExist(err) {
		return err
	}
	path := filepath.Join(m.Control, AdmissionLockName)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	created := err == nil
	if os.IsExist(err) {
		f, err = os.OpenFile(path, os.O_RDWR, 0)
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	committed := false
	defer func() {
		if !committed && created {
			_ = os.Remove(path)
		}
	}()
	if err := lock.Lock(f); err != nil {
		return err
	}
	defer func() { _ = lock.Unlock(f) }()
	gate, err := json.Marshal(Gate{State: StateOpen, Env: m.Env, Incarnation: m.Incarnation})
	if err != nil {
		return err
	}
	marker, err := json.Marshal(m)
	if err != nil {
		return err
	}
	made, err := fsq.CreateNewFile(gatePath, gate, 0600)
	if made {
		defer func() {
			if !committed {
				_ = os.Remove(gatePath)
				_ = fsq.SyncDir(m.Control)
			}
		}()
	}
	if err != nil {
		return err
	}
	if !made {
		return ErrControlBound
	}
	committed, err = fsq.CreateNewFile(BindingPath(m.RootPath), marker, 0600)
	if err != nil {
		return err
	}
	if !committed {
		return ErrAlreadyBound
	}
	return nil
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

// withIdleWriters keeps the family lock and any older child lease locks
// exclusive until publication. Never create lock files inside children.
func withIdleWriters(root string, publish func() error) error {
	children, err := directChildRoots(root)
	if err != nil {
		return err
	}
	for _, r := range append([]string{root}, children...) {
		flags := os.O_RDWR
		if r == root {
			flags |= os.O_CREATE
		}
		f, err := os.OpenFile(filepath.Join(r, "meta", WritersLockName), flags, 0600)
		if r != root && os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		ok, err := lock.TryLock(f)
		if err != nil {
			return err
		}
		if !ok {
			return writersActive(r)
		}
	}
	return publish()
}

// WritersActiveError is a typed WRITERS_ACTIVE refusal.
type WritersActiveError struct {
	Root string
	Name string // hint: which companion holds the lease
	// Remote is the family root that a running amq-remote serves; empty when
	// none does.
	Remote string
}

func (e *WritersActiveError) Error() string {
	if e.Name != "" {
		text := fmt.Sprintf("WRITERS_ACTIVE: %s; stop %s", e.Root, e.Name)
		if e.Remote != "" {
			root := hookfile.ShellQuote(e.Remote)
			text += fmt.Sprintf("; to stop amq-remote, first run amq-remote service status --root %s; if the login service runs this queue, amq-remote service uninstall stops it and removes the one login service of this user, for all sessions; if not, end the process amq-remote up --root %s", root, root)
		}
		return text
	}
	return fmt.Sprintf("WRITERS_ACTIVE: %s; stop the companion serving this root", e.Root)
}

// WriterLease holds a shared lock on zap-writers.lock for the process
// lifetime. A long-running companion takes one lease per root it serves.
type WriterLease struct {
	file *os.File
	base *os.File
	root string
}

// Root returns the root this lease covers.
func (l *WriterLease) Root() string { return l.root }

// Release drops the writer lease. It is idempotent and nil-safe.
func (l *WriterLease) Release() {
	if l == nil || l.file == nil {
		return
	}
	if l.base != nil {
		zapfence.Drop(l.base)
	}
	_ = lock.Unlock(l.file)
	_ = l.file.Close()
	l.file = nil
}

// AcquireWriterLease takes LOCK_SH on <root>/meta/zap-writers.lock and
// checks the gate. Registration also excludes existing unregistered writers.
// A registered root whose gate is not open returns
// a *Refusal. The lease is held for the process lifetime; the companion
// does no per-unit gate check in the roots it leases.
func AcquireWriterLease(root string) (*WriterLease, error) {
	return acquireWriterLease(root, lock.LockShared)
}

// AcquireWriterLeaseContext bounds the wait for a writer lease. Once
// acquired, the caller keeps it until Release, even if ctx is canceled.
func AcquireWriterLeaseContext(ctx context.Context, root string) (*WriterLease, error) {
	return acquireWriterLease(root, func(file *os.File) error { return lock.LockSharedContext(ctx, file) })
}

func acquireWriterLease(root string, take func(*os.File) error) (_ *WriterLease, admissionErr error) {
	defer classifyAdmission(&admissionErr)
	base, err := FamilyBase(root)
	if err != nil {
		return nil, err
	}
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
	if err := take(f); err != nil {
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
	if err := verifyAdmission(base, m); err != nil {
		_ = lock.Unlock(f)
		_ = f.Close()
		return nil, err
	}
	// Check the gate under the lease.
	g, err := m.readGate()
	if err != nil {
		_ = lock.Unlock(f)
		_ = f.Close()
		return nil, err
	}
	if g.State != StateOpen {
		_ = lock.Unlock(f)
		_ = f.Close()
		return nil, &Refusal{Root: root, State: g.State, Reason: g.Reason, Remedy: remedyFor(g.Reason, root, g.Env)}
	}
	// Hold the family base in zapfence.
	pinned, err := holdBase(base, m)
	if err != nil {
		_ = lock.Unlock(f)
		_ = f.Close()
		return nil, err
	}
	return &WriterLease{file: f, root: root, base: pinned}, nil
}

// Incarnation returns the marker's incarnation id ("" if unregistered).
func (h *Handle) Incarnation() string { return h.incarnation }

// AdmitAll admits a set of roots in ascending env-id order. Unregistered
// roots are admitted without a lock. On the first refusal, every
// already-taken handle is released. The caller releases all returned
// handles.
func AdmitAll(roots ...string) (_ []*Handle, admissionErr error) {
	defer classifyAdmission(&admissionErr)
	// An environment label can be shared by distinct families. Deduplicate by the verified base.
	type entry struct {
		root string
		env  string
		base string
	}
	var entries []entry
	seen := map[string]bool{}
	for _, root := range roots {
		base, err := FamilyBase(root)
		if err != nil {
			return nil, err
		}
		m, present, err := LoadMarker(base)
		if err != nil {
			return nil, err
		}
		env := ""
		if present {
			// Verify binding BEFORE dedup: a copied root in the same env
			// must not skip the BINDING_COPIED check.
			if err := verifyAdmission(base, m); err != nil {
				return nil, err
			}
			env = m.Env
		}
		key := base
		if present {
			key = m.RootPath
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		entries = append(entries, entry{root: root, env: env, base: key})
	}
	// Sort by env (unregistered roots sort first, by path).
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].env != entries[j].env {
			return entries[i].env < entries[j].env
		}
		return entries[i].base < entries[j].base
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

// WithClosedFamily serializes offline operations against gate transitions,
// companion leases and admitted writes, in that order. No write hold is issued.
func WithClosedFamily(root string, run func(*fsq.DeliveryRoot, *fsq.DeliveryRoot, Marker, Gate, *Stage) error) error {
	return withLockedFamily(root, false, run)
}

// WithTransferFamily pins the closed family for a transfer only. Offline
// commands cannot export or import through a transaction fence.
func WithTransferFamily(root string, run func(*fsq.DeliveryRoot, *fsq.DeliveryRoot, Marker, Gate) error) error {
	return withLockedFamily(root, true, func(b, c *fsq.DeliveryRoot, m Marker, g Gate, stage *Stage) error {
		if stage != nil {
			return ErrClosed
		}
		return run(b, c, m, g)
	})
}

func withLockedFamily(root string, transfer bool, run func(*fsq.DeliveryRoot, *fsq.DeliveryRoot, Marker, Gate, *Stage) error) error {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return ErrUnsupportedOS
	}
	base, err := canonical(root)
	if err != nil {
		return err
	}
	family, err := FamilyBase(base)
	if err != nil {
		return err
	}
	if family != base {
		return ErrNotFamilyBase
	}
	_, m, err := Status(base)
	if err != nil {
		return err
	}
	base = m.RootPath // An export records this path.
	control, err := canonical(m.Control)
	if err != nil || control != m.Control {
		return fmt.Errorf("UNSUPPORTED_STATE: keep the physical control and queue directories separate")
	}
	b, err := pinFamilyDirectory(base)
	if err != nil {
		return err
	}
	defer func() { _ = b.Close() }()
	c, err := pinFamilyDirectory(control)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if err := CheckOutside(base, c.FileInfo()); err != nil {
		return err
	}
	if err := CheckOutside(control, b.FileInfo()); err != nil {
		return err
	}

	if !c.FileInfo().IsDir() || c.FileInfo().Mode().Perm()&0077 != 0 {
		return fmt.Errorf("UNSUPPORTED_STATE: use a private control directory")
	}
	for _, l := range []struct {
		dir  *fsq.DeliveryRoot
		name string
	}{
		{c, ControlLockName}, {b, filepath.Join("meta", WritersLockName)}, {c, AdmissionLockName},
	} {
		f, info, err := l.dir.OpenRegularNoFollow(l.name)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		if !fsq.SingleLink(info) {
			return fmt.Errorf("UNSUPPORTED_STATE: inspect aliased lock %s", l.name)
		}
		if l.dir == b {
			ok, err := lock.TryLock(f)
			if err != nil {
				return err
			}
			if !ok {
				return writersActive(base)
			}
		} else if err := lock.Lock(f); err != nil {
			return err
		}
	}
	if err := b.VerifyBase(); err != nil {
		return err
	}
	if err := c.VerifyBase(); err != nil {
		return err
	}
	var now Marker
	var g Gate
	for _, rec := range []struct {
		dir   *fsq.DeliveryRoot
		name  string
		value any
	}{
		{c, GateName, &g}, {b, filepath.Join("meta", MarkerName), &now},
	} {
		raw, err := rec.dir.ReadRegularNoFollow(rec.name)
		if err != nil {
			return err
		}
		if format.RejectDuplicateJSONKeysFold(raw, "") != nil || json.Unmarshal(raw, rec.value) != nil {
			return fmt.Errorf("UNSETTLED_STATE: inspect ambiguous slot metadata in %s", rec.name)
		}
	}
	if now != m || g.Env != m.Env || g.Incarnation != m.Incarnation {
		return &BindingCopiedError{Root: base}
	}
	if err := VerifyBinding(base, now); err != nil {
		return err
	}
	if transfer {
		if g.State != StateClosed || g.Reason != ReasonTransferFence {
			return ErrClosed
		}
	} else if g.State != StateClosed || (g.Reason != ReasonManualPause && g.Reason != ReasonStaged) {
		return &Refusal{Root: base, State: g.State, Reason: g.Reason, Remedy: "stop writers and pause the family first"}
	}
	stage, err := ReadStage(m, g)
	if err != nil {
		return err
	}
	return run(b, c, m, g, stage)
}

// CheckOutside compares physical ancestors of a resolved directory. Distinct
// spellings can name the same directory on a case-insensitive volume.
func CheckOutside(dir string, excluded ...os.FileInfo) error {
	for {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("UNSUPPORTED_STATE: use a physical directory")
		}
		for _, base := range excluded {
			if os.SameFile(base, info) {
				return errNotSeparate
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

func pinFamilyDirectory(path string) (*fsq.DeliveryRoot, error) {
	id, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		return nil, err
	}
	return fsq.OpenDeliveryRoot(path, id)
}

// ProbeIdle checks lifetime leases and routed writes without creating files
// or waiting. This is a snapshot. The transfer fence takes both locks again.
func ProbeIdle(root string) error {
	_, m, err := Status(root)
	if err != nil {
		return err
	}
	for _, item := range []struct{ dir, name string }{
		{m.RootPath, filepath.Join("meta", WritersLockName)},
		{m.Control, AdmissionLockName},
	} {
		dir, err := pinFamilyDirectory(item.dir)
		if err != nil {
			return err
		}
		defer func() { _ = dir.Close() }()
		f, info, err := dir.OpenRegularNoFollow(item.name)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		if !fsq.SingleLink(info) {
			return fmt.Errorf("UNSUPPORTED_STATE: aliased lock %s", item.name)
		}
		ok, err := lock.TryLock(f)
		if err != nil {
			return err
		}
		if !ok {
			return writersActive(m.RootPath)
		}
	}
	return VerifyBinding(m.RootPath, m)
}
