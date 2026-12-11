// Package zapgate admits AMQ write units into an environment registered as a
// zap slot. A paused gate refuses new admissions and drains in-flight ones.
//
// Binding: a root that carries meta/zap-binding is a registered family
// member. The marker's dev+ino must match the root it sits in, or every
// admission refuses BINDING_COPIED. An unregistered root pays one stat and
// admits.
//
// Gate protocol: pause writes {closing, manual-pause} by atomic rename,
// then takes LOCK_EX on C/admission.lock and writes {closed, manual-pause}.
// resume reopens only a manual-pause gate. Admission takes LOCK_SH, reads
// C/gate, and refuses unless state is open.
//
// Lock order: admission comes before every per-domain lock. A set of envs is
// taken in ascending env-id order. Nested work receives the *Handle and
// never reads the gate again.
package zapgate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// MarkerName is the host-local binding file under a root's meta directory.
const MarkerName = "zap-binding"

// AdmissionLockName is the control-directory lock file.
const AdmissionLockName = "admission.lock"

// GateName is the control-directory gate file.
const GateName = "gate"

// Gate states.
const (
	StateOpen    = "open"
	StateClosing = "closing"
	StateClosed  = "closed"
)

// Gate reasons.
const (
	ReasonManualPause   = "manual-pause"
	ReasonTransferFence = "transfer-fence"
	ReasonSurrendered   = "surrendered"
	ReasonRecovery      = "recovery"
)

// Errors.
var (
	ErrClosed        = errors.New("zapgate: gate closed")
	ErrBindingCopied = errors.New("zapgate: BINDING_COPIED")
	ErrAlreadyBound  = errors.New("zapgate: root already has a binding")
	ErrNotBound      = errors.New("zapgate: root has no binding")
)

// Marker is the host-local binding record under meta/zap-binding.
type Marker struct {
	Env         string `json:"env"`
	Incarnation string `json:"incarnation"`
	Control     string `json:"control"`
	Dev         uint64 `json:"dev"`
	Ino         uint64 `json:"ino"`
}

// Gate is the C/gate record.
type Gate struct {
	State      string `json:"state"`
	Reason     string `json:"reason"`
	Generation uint64 `json:"generation"`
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

// VerifyBinding checks the marker's dev+ino against the root's directory
// identity. Returns ErrBindingCopied on mismatch.
func VerifyBinding(root string, m Marker) error {
	id, err := fsq.StableTreeIdentity(root)
	if err != nil {
		return err
	}
	wantDev, wantIno, err := parseTreeIdentity(id)
	if err != nil {
		return err
	}
	if wantDev != m.Dev || wantIno != m.Ino {
		return ErrBindingCopied
	}
	return nil
}

// Handle is one admission. Release drops the shared lock. A Handle is
// single-use: pass it to nested work; never read the gate again.
type Handle struct {
	lockFile *os.File
	root     string
	released bool
}

// Root returns the root this handle admitted.
func (h *Handle) Root() string { return h.root }

// Release drops the shared admission lock. It is idempotent.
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
}

// Admit takes shared admission on root's slot. An unregistered root returns
// a Handle with no lock file (Release is a no-op). A registered root whose
// marker does not match its directory refuses ErrBindingCopied. A closing
// or closed gate refuses with a *Refusal.
func Admit(root string) (*Handle, error) {
	m, present, err := LoadMarker(root)
	if err != nil {
		return nil, err
	}
	if !present {
		return &Handle{root: root}, nil
	}
	if err := VerifyBinding(root, m); err != nil {
		return nil, err
	}
	return admitWithMarker(root, m)
}

func admitWithMarker(root string, m Marker) (*Handle, error) {
	lockPath := filepath.Join(m.Control, AdmissionLockName)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("zapgate: open admission lock: %w", err)
	}
	if err := lock.LockShared(f); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("zapgate: take shared admission: %w", err)
	}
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
	return &Handle{lockFile: f, root: root}, nil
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
// {closed, manual-pause}. It returns once the gate is closed.
func Pause(root string) error {
	m, present, err := LoadMarker(root)
	if err != nil {
		return err
	}
	if !present {
		return ErrNotBound
	}
	if err := VerifyBinding(root, m); err != nil {
		return err
	}
	g, err := ReadGate(m.Control)
	if err != nil {
		return err
	}
	g.State = StateClosing
	g.Reason = ReasonManualPause
	g.Generation++
	if err := WriteGate(m.Control, g); err != nil {
		return err
	}
	return lock.WithExclusiveFileLock(filepath.Join(m.Control, AdmissionLockName), func() error {
		g.State = StateClosed
		return WriteGate(m.Control, g)
	})
}

// Resume reopens a manual-pause gate. Other reasons refuse.
func Resume(root string) error {
	m, present, err := LoadMarker(root)
	if err != nil {
		return err
	}
	if !present {
		return ErrNotBound
	}
	if err := VerifyBinding(root, m); err != nil {
		return err
	}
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
	m, present, err := LoadMarker(root)
	if err != nil {
		return Gate{}, Marker{}, err
	}
	if !present {
		return Gate{}, Marker{}, ErrNotBound
	}
	if err := VerifyBinding(root, m); err != nil {
		return Gate{}, Marker{}, err
	}
	g, err := ReadGate(m.Control)
	return g, m, err
}

// SlotAdd registers root (and its direct child roots) as a new slot under
// control C. It refuses if any family member already has a marker.
func SlotAdd(root, control, env, incarnation string) error {
	if env == "" || incarnation == "" {
		return fmt.Errorf("zapgate: env and incarnation are required")
	}
	if err := os.MkdirAll(control, 0o700); err != nil {
		return err
	}
	// Create C/admission.lock and C/gate.
	if _, present, err := LoadMarker(root); err != nil {
		return err
	} else if present {
		return ErrAlreadyBound
	}
	// Initialize the gate under exclusive admission so a concurrent admit
	// sees a consistent state.
	if err := lock.WithExclusiveFileLock(filepath.Join(control, AdmissionLockName), func() error {
		if _, err := os.Stat(filepath.Join(control, GateName)); err == nil {
			return fmt.Errorf("zapgate: control directory already has a gate: %s", control)
		} else if !os.IsNotExist(err) {
			return err
		}
		return WriteGate(control, Gate{State: StateOpen, Reason: "", Generation: 0})
	}); err != nil {
		return err
	}
	id, err := fsq.StableTreeIdentity(root)
	if err != nil {
		return err
	}
	dev, ino, err := parseTreeIdentity(id)
	if err != nil {
		return err
	}
	m := Marker{Env: env, Incarnation: incarnation, Control: control, Dev: dev, Ino: ino}
	if err := writeMarker(root, m); err != nil {
		return err
	}
	// Stamp every direct child root.
	children, err := directChildRoots(root)
	if err != nil {
		return err
	}
	for _, child := range children {
		if _, present, err := LoadMarker(child); err != nil {
			return err
		} else if present {
			return ErrAlreadyBound
		}
		cid, err := fsq.StableTreeIdentity(child)
		if err != nil {
			return err
		}
		cdev, cino, err := parseTreeIdentity(cid)
		if err != nil {
			return err
		}
		cm := Marker{Env: env, Incarnation: incarnation, Control: control, Dev: cdev, Ino: cino}
		if err := writeMarker(child, cm); err != nil {
			return err
		}
	}
	return nil
}

// Rebind refreshes a copied root's marker dev+ino. It refuses unless the
// gate is open.
func Rebind(root string) error {
	m, present, err := LoadMarker(root)
	if err != nil {
		return err
	}
	if !present {
		return ErrNotBound
	}
	g, err := ReadGate(m.Control)
	if err != nil {
		return err
	}
	if g.State != StateOpen {
		return &Refusal{Root: root, State: g.State, Reason: g.Reason, Remedy: remedyFor(g.Reason, root)}
	}
	id, err := fsq.StableTreeIdentity(root)
	if err != nil {
		return err
	}
	dev, ino, err := parseTreeIdentity(id)
	if err != nil {
		return err
	}
	m.Dev = dev
	m.Ino = ino
	return writeMarker(root, m)
}

func writeMarker(root string, m Marker) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = fsq.WriteFileAtomicFollowLinks(filepath.Join(root, "meta"), MarkerName, data, 0o600)
	return err
}

// directChildRoots returns the session child roots directly under root.
// AMQ session roots live at <base>/session-<name> or under .agent-mail; we
// scan for directories that carry meta/config.json with a parent marker.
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
		name := e.Name()
		if !strings.HasPrefix(name, "session") && name != ".agent-mail" {
			continue
		}
		child := filepath.Join(root, name)
		if name == ".agent-mail" {
			// Scan one level deeper for session roots.
			sub, err := os.ReadDir(child)
			if err != nil {
				continue
			}
			for _, se := range sub {
				if !se.IsDir() || !strings.HasPrefix(se.Name(), "session") {
					continue
				}
				sc := filepath.Join(child, se.Name())
				if _, err := os.Stat(filepath.Join(sc, "meta", "config.json")); err == nil {
					out = append(out, sc)
				}
			}
			continue
		}
		if _, err := os.Stat(filepath.Join(child, "meta", "config.json")); err == nil {
			out = append(out, child)
		}
	}
	sort.Strings(out)
	return out, nil
}

func parseTreeIdentity(id string) (dev, ino uint64, err error) {
	// fsq.StableTreeIdentity returns "v1:<goos>:<hex-dev>:<hex-ino>" on unix.
	parts := strings.Split(id, ":")
	if len(parts) != 4 || parts[0] != "v1" {
		return 0, 0, fmt.Errorf("zapgate: unexpected tree identity form: %q", id)
	}
	dev, err = parseHexUint(parts[2])
	if err != nil {
		return 0, 0, err
	}
	ino, err = parseHexUint(parts[3])
	if err != nil {
		return 0, 0, err
	}
	return dev, ino, nil
}

func parseHexUint(s string) (uint64, error) {
	var v uint64
	if _, err := fmt.Sscanf(s, "%x", &v); err != nil {
		return 0, err
	}
	return v, nil
}
