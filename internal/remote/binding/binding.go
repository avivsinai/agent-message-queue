// Package binding stores which live sessions the machine agent serves, one
// binding per session. `amq-remote attach --self` writes a binding at the
// moment the owner consents inside that session; the machine agent writes
// it again only to restore that share for the same identity and the same
// recorded session, never after a detach. The machine agent inside
// `amq-remote serve` reads the binding of a channel's session for each
// owner message. A request keeps the binding it was submitted under, so a
// later attach never moves work that is already running.
package binding

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// EnvPath overrides the binding file location (tests, alternate homes).
const EnvPath = "AMQ_REMOTE_BINDING"

// maxBindingBytes bounds a binding file read.
const maxBindingBytes = 64 * 1024

// Carriers. A mailbox binding delivers each prompt as an AMQ message to
// Handle and completes on its final reply; the handle is the identity, and
// noticing the message is the handle owner's business (a wake, a built-in
// consumer, monitor, or the next drain). A native binding submits into the
// exact native session through amq-remote. The zero value is native.
const (
	CarrierMailbox = "mailbox"
	CarrierNative  = "native"
)

// Binding names what the Buzz agent drives: an AMQ handle, or one native
// session.
type Binding struct {
	// Carrier is CarrierMailbox or CarrierNative (empty means native).
	Carrier string `json:"carrier,omitempty"`
	// Root is the AMQ root: the handle's queue, or the root whose
	// amq-remote endpoint owns Target.
	Root string `json:"root"`
	// Handle is the AMQ handle a mailbox binding delivers to.
	Handle string `json:"handle,omitempty"`
	// Target is the endpoint target id, for example claude:12345.
	Target string `json:"target,omitempty"`
	// NativeSession is the native identity the owner shared. The endpoint
	// refuses every command once the target is attached to another one.
	NativeSession string `json:"native_session,omitempty"`
	// HarnessSession is the session id of the harness behind a mailbox
	// handle (a pi chat's), as that harness publishes it; empty for a native
	// binding and when it is not known. It is never a native target's
	// session, so nothing that keys on NativeSession reads it.
	HarnessSession string `json:"harness_session,omitempty"`
	// Display is human text for replies; never an identity.
	Display string `json:"display,omitempty"`
	// Identity is the session identity that decides name reuse (see
	// SessionIdentity); empty in a binding written before it was recorded.
	Identity string `json:"identity,omitempty"`
	// Harness is the harness kind that runs the session (claude, codex, pi);
	// empty when it was not detected.
	Harness string `json:"harness,omitempty"`
	// Holder is the harness process of the session, recorded so that a
	// session that ended can be proven ended; zero when it is not known.
	Holder launch.HolderIdentity `json:"holder,omitzero"`
	// Label is the human name of the session and of its Buzz agent:
	// "<harness> · <project>/<session> @ <machine>".
	Label string `json:"label,omitempty"`
	// Machine is the short name of the machine that holds the binding.
	Machine string `json:"machine,omitempty"`
	// AppServer is the Codex app-server thread that runs the session, which
	// has no session process to hold; zero for other harnesses.
	AppServer AppServerThread `json:"app_server,omitzero"`
	// Seat is the AMQ root and handle of the pi session a native binding
	// serves; zero for other harnesses and in a binding written before it
	// was recorded.
	Seat Seat `json:"seat,omitzero"`
	// Cwd is the session's working directory when the binding was written;
	// empty when it was not known.
	Cwd string `json:"cwd,omitempty"`
	// Transcript is the Claude session's transcript as the session itself
	// named it, or the Codex thread's rollout file, when the binding was
	// written; empty when it was not known. The session mirror reads it when
	// the Claude session registry names none, and always for Codex.
	Transcript string `json:"transcript,omitempty"`
	// ConfigDir is the Claude configuration directory of a Claude session
	// ($CLAUDE_CONFIG_DIR, else ~/.claude) as the session's own environment
	// named it when the binding was written; empty for other harnesses and
	// in a binding written before it was recorded. Doctor checks the hooks
	// in its settings.json.
	ConfigDir string `json:"config_dir,omitempty"`
	// Name is the binding's name; it is the file name, not stored in it.
	Name    string `json:"-"`
	BoundAt string `json:"bound_at"`
	// Removed is set only in a tombstone: why the binding was removed
	// (RemovedEnded, RemovedDetached or RemovedMoved). Empty in a tombstone
	// written before it was recorded.
	Removed string `json:"removed,omitempty"`
}

// Seat is a pi session's AMQ root and handle.
type Seat struct {
	Root   string `json:"root"`
	Handle string `json:"handle"`
}

// PiSeat is the AMQ root and handle of the pi session b serves: a mailbox
// binding's root and handle, a native binding's Seat, else its root and the
// handle in its target.
func (b Binding) PiSeat() (root, handle string) {
	if b.Mailbox() {
		return b.Root, b.Handle
	}
	if b.Seat.Handle != "" {
		return b.Seat.Root, b.Seat.Handle
	}
	return b.Root, strings.TrimPrefix(b.Target, "pi:")
}

// Serves reports whether b is a native binding of the session that the
// endpoint of root names target, attached as native.
func (b Binding) Serves(root, target, native string) bool {
	if b.Mailbox() || b.NativeSession != native {
		return false
	}
	if b.Seat.Handle != "" {
		return canonicalRoot(b.Seat.Root) == canonicalRoot(root) && "pi:"+b.Seat.Handle == target
	}
	return b.Target == target
}

// Why a binding was removed, recorded in its tombstone.
const (
	RemovedEnded    = "ended"    // its session was proven ended
	RemovedDetached = "detached" // the owner detached it; the session may still run
	RemovedMoved    = "moved"    // the same session attached again under another name
)

// Mailbox reports whether b delivers through an AMQ handle.
func (b Binding) Mailbox() bool { return b.Carrier == CarrierMailbox }

// NativeWithoutQueue reports whether b has no queue seat that can receive a
// retry wake. Its owner needs a Buzz instruction instead.
func (b Binding) NativeWithoutQueue() bool { return !b.Mailbox() && b.Seat.Handle == "" }

// Same reports whether two bindings name the same destination.
func (b Binding) Same(o Binding) bool {
	if b.Mailbox() != o.Mailbox() {
		return false
	}
	if b.Mailbox() {
		return b.SessionIdentity() == o.SessionIdentity()
	}
	// A root is an identity, so spelling (a trailing slash) does not matter,
	// including for values read back from an older file.
	sameRoot := filepath.Clean(b.Root) == filepath.Clean(o.Root)
	return sameRoot && b.Target == o.Target && b.NativeSession == o.NativeSession
}

// SameRoot reports whether a and b name the same root directory after cleaning
// and symlink resolution.
func SameRoot(a, b string) bool {
	return a != "" && b != "" && canonicalRoot(a) == canonicalRoot(b)
}

// SessionIdentity is the session b serves, the key that decides whether an
// attach reuses b's name: the recorded Identity, else one derived from the
// destination, so a binding written before Identity was recorded keeps its
// name for the same session.
func (b Binding) SessionIdentity() string {
	switch {
	case b.Identity != "":
		return b.Identity
	case b.Mailbox():
		return "mailbox:" + b.Handle + "@" + canonicalRoot(b.Root)
	}
	return "native:" + b.Target + "\x00" + b.NativeSession + "\x00" + canonicalRoot(b.Root)
}

// RecordedSession is the session id b recorded: NativeSession or
// HarnessSession when set, else the file stem of its transcript; "" when
// none is known.
func (b Binding) RecordedSession() string {
	if b.NativeSession != "" {
		return b.NativeSession
	}
	if b.HarnessSession != "" {
		return b.HarnessSession
	}
	if b.Transcript == "" {
		return ""
	}
	return strings.TrimSuffix(filepath.Base(b.Transcript), filepath.Ext(b.Transcript))
}

// SameSession reports whether b and o record the same running harness
// session: the same harness and the same recorded session id. A binding that
// records no harness or no session id is the same session as nothing.
func (b Binding) SameSession(o Binding) bool {
	id := b.RecordedSession()
	return b.Harness != "" && b.Harness == o.Harness && id != "" && id == o.RecordedSession()
}

// SharedChannel returns the mailbox binding in all that carries the owner
// channel of b's session, when b is a native binding and that mailbox binding
// records the same session and is not proven ended. A session has one
// channel, and its mailbox binding carries it.
func SharedChannel(b Binding, all []Binding, inspect Inspector) (Binding, bool) {
	if b.Mailbox() {
		return Binding{}, false
	}
	for _, o := range all {
		if !o.Mailbox() || o.Name == LegacyName || ValidName(o.Name) != nil || !o.SameSession(b) {
			continue
		}
		if state, _ := inspect(o); state != Ended {
			return o, true
		}
	}
	return Binding{}, false
}

// NativeIdentity is the session identity of a native session: its harness,
// root and working directory, symlinks resolved, not its process or native
// session id, so the same session coming back to the same place is the same
// identity.
func NativeIdentity(kind, root, cwd string) string {
	return "native:" + kind + "\x00" + canonicalRoot(cwd) + "\x00" + canonicalRoot(root)
}

// AppServerThread names a thread of a Codex app-server daemon, and the
// daemon process that had it loaded when it was bound: only that same daemon
// saying the thread is no longer loaded proves the session ended.
type AppServerThread struct {
	Socket string                `json:"socket"`
	Thread string                `json:"thread"`
	Daemon launch.HolderIdentity `json:"daemon,omitzero"`
}

// Inspector reports a binding's liveness with its evidence. Binding.Liveness
// is the inspector that needs no harness; a caller that can ask a harness
// (a Codex app-server) passes its own.
type Inspector func(Binding) (State, string)

// State is the liveness of a bound session.
type State string

// Liveness states. Only Ended is proof; Unknown is never treated as ended.
const (
	Live    State = "live"
	Ended   State = "ended"
	Unknown State = "unknown"
)

// Liveness reports whether b's session still runs, with the evidence. It is
// Ended only when that is proven: the root is gone, or the holder process is
// not running, runs with another start token, or ran in another boot. A
// binding without a holder is Unknown, except a native Claude binding from
// before holders were recorded, which is Ended when the pid in its target is
// not running.
func (b Binding) Liveness() (State, string) {
	if _, err := os.Stat(b.Root); errors.Is(err, os.ErrNotExist) {
		return Ended, "root is gone"
	} else if err != nil {
		return Unknown, err.Error()
	}
	h := b.Holder
	if pid, ok := strings.CutPrefix(b.Target, "claude:"); ok && h.PID <= 0 && !b.Mailbox() {
		h.PID, _ = strconv.Atoi(pid)
	}
	if h.PID <= 0 {
		return Unknown, "no holder recorded"
	}
	switch state, evidence := launch.InspectHolder(h); state {
	case launch.LeaseStale:
		return Ended, evidence
	case launch.LeaseValid:
		return Live, evidence
	default:
		return Unknown, evidence
	}
}

// Machine is this machine's short name for labels: the first label of the
// host name, lowercased, at most 32 characters of [a-z0-9-]; empty when the
// host name is unknown.
func Machine() string {
	host, err := os.Hostname()
	if err != nil {
		return ""
	}
	first, _, _ := strings.Cut(host, ".")
	var b strings.Builder
	for _, r := range strings.ToLower(first) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 32 {
		out = strings.Trim(out[:32], "-")
	}
	return out
}

// maxLabel bounds a label to the longest Buzz agent display name.
const maxLabel = 120

// SessionLabel is the human name of a session and of its Buzz agent,
// "<harness> · <place> @ <machine>", at most maxLabel characters. A long
// place is cut, never the machine, which tells two machines' agents apart.
func SessionLabel(harness, place, machine string) string {
	head, tail := harness+" · ", ""
	if machine != "" {
		tail = " @ " + machine
	}
	room := max(maxLabel-len([]rune(head))-len([]rune(tail)), 0)
	if r := []rune(place); len(r) > room {
		place = string(r[:room])
	}
	label := []rune(head + place + tail)
	return string(label[:min(len(label), maxLabel)])
}

// MachineRoot is the per-machine root, ~/.amq/remote/root: the root a link
// lives in unless --root names another, and the root of a native session
// outside AMQ (attach --self --native, and the approval hook).
func MachineRoot() (string, error) {
	home, err := amqhome.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "remote", "root"), nil
}

// EnsureMachineRoot creates the machine root, each directory 0700, and
// refuses a symlink or non-directory on the way.
func EnsureMachineRoot() (string, error) {
	home, err := amqhome.EnsureDir()
	if err != nil {
		return "", err
	}
	dir := home
	for _, part := range []string{"remote", "root"} {
		dir = filepath.Join(dir, part)
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("%s is not a plain directory; refusing", dir)
		}
	}
	return dir, nil
}

// canonicalRoot is root with its symlinks resolved, so one root reached
// through two spellings is one identity; the clean path when it does not
// resolve.
func canonicalRoot(root string) string {
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		return resolved
	}
	return filepath.Clean(root)
}

// Valid reports whether b is complete for its carrier.
func (b Binding) Valid() error {
	if !filepath.IsAbs(b.Root) {
		return errors.New("binding root must be absolute")
	}
	switch b.Carrier {
	case CarrierMailbox:
		if b.Seat != (Seat{}) {
			return errors.New("mailbox binding must not name a pi seat")
		}
		// A mailbox binding never names a native session, so nothing that
		// keys on one (the Claude Stop receiver) treats it as native.
		if b.Target != "" || b.NativeSession != "" {
			return errors.New("mailbox binding must not name a native target or session")
		}
		return fsq.ValidateHandle(b.Handle)
	case "", CarrierNative:
		if b.Seat != (Seat{}) && (!filepath.IsAbs(b.Seat.Root) || fsq.ValidateHandle(b.Seat.Handle) != nil) {
			return errors.New("a native binding's pi seat needs an absolute root and a valid handle")
		}
		if b.Target == "" || b.NativeSession == "" {
			return errors.New("native binding needs a target and a native session")
		}
		return nil
	}
	return fmt.Errorf("unknown binding carrier %q", b.Carrier)
}

// ErrNone is returned when no session is bound.
var ErrNone = errors.New("no session is bound; run /amq-remote (Claude Code) or $amq-remote (Codex) in a session")

// Path is the binding file: $AMQ_REMOTE_BINDING, or ~/.amq/remote/binding.json.
func Path() (string, error) {
	if p := strings.TrimSpace(os.Getenv(EnvPath)); p != "" {
		if !filepath.IsAbs(p) {
			return "", fmt.Errorf("%s must be absolute", EnvPath)
		}
		return filepath.Clean(p), nil
	}
	dir, err := amqhome.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "remote", "binding.json"), nil
}

// Read returns the current binding, or ErrNone.
func Read() (Binding, error) {
	path, err := confinedPath(false)
	if err != nil {
		return Binding{}, err
	}
	return read(path)
}

// writeStore atomically replaces rel below remote, the directory that holds
// the binding file. The directory above it (the AMQ home by default) anchors
// the write, so no directory from remote down is followed as a link.
func writeStore(remote, rel string, raw []byte) error {
	_, err := fsq.WriteStateFile(filepath.Dir(remote), filepath.Join(filepath.Base(remote), rel), append(raw, '\n'), 0o600)
	return err
}

// writeBindingsFile atomically replaces file in dir, the bindings directory.
func writeBindingsFile(dir, file string, raw []byte) error {
	return writeStore(filepath.Dir(dir), filepath.Join(filepath.Base(dir), file), raw)
}

// transact runs fn under the binding's interprocess lock, after confining
// its directory.
func transact(fn func(path string) error) error {
	return transactUntil(nil, fn)
}

func transactUntil(stopped func() bool, fn func(path string) error) error {
	if !lock.AdvisoryLockAvailable() {
		return errors.New("refusing to change the binding without an advisory file lock")
	}
	path, err := confinedPath(true)
	if err != nil {
		return err
	}
	if stopped == nil {
		return lock.WithExclusiveFileLock(path+".lock", func() error { return fn(path) })
	}
	return lock.WithExclusiveFileLockUntil(path+".lock", stopped, func() error { return fn(path) })
}

// confinedPath returns the binding path after checking that no directory
// between the home (or the override's parent) and the file is a symlink.
// With create, the AMQ home is made and checked by amqhome and missing
// directories below it are made one at a time with mode 0700.
func confinedPath(create bool) (string, error) {
	path, err := Path()
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(path)
	base := dir
	if os.Getenv(EnvPath) == "" {
		if create {
			if _, err := amqhome.EnsureDir(); err != nil {
				return "", err
			}
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = home
	}
	rel, err := filepath.Rel(base, dir)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("binding directory %s escapes %s", dir, base)
	}
	// Under the home, check each directory below it (the home itself may be
	// a symlink on some systems). An override checks its own directory.
	cur := base
	parts := []string{}
	if rel != "." {
		parts = strings.Split(rel, string(filepath.Separator))
	}
	if os.Getenv(EnvPath) != "" {
		// An override must be canonical: no symlink anywhere on its chain,
		// below an ancestor this user owns. The missing levels are made by
		// the loop below, one Mkdir + Lstat at a time:
		// MkdirAll would follow a symlink swapped in after this check.
		existing, err := canonicalAncestor(dir)
		if err != nil {
			return "", err
		}
		if existing != dir && !create {
			return path, nil // nothing bound yet; read reports ErrNone
		}
		cur, parts = existing, []string{}
		if r, _ := filepath.Rel(existing, dir); r != "." {
			parts = strings.Split(r, string(filepath.Separator))
		}
		if overrideCheckedHook != nil {
			overrideCheckedHook()
		}
	}
	for _, part := range parts {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) && create {
			if err := os.Mkdir(cur, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				return "", err
			}
			fi, err = os.Lstat(cur)
		}
		if errors.Is(err, os.ErrNotExist) && !create {
			return path, nil // nothing bound yet; read reports ErrNone
		}
		if err != nil {
			return "", err
		}
		if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("binding directory %s is not a plain directory; refusing", cur)
		}
	}
	return path, nil
}

// read reads the leaf no-follow and bounded; the opened file must be a
// regular file.
func read(path string) (Binding, error) {
	if !noFollowSupported {
		return Binding{}, errors.New("the binding needs a no-follow file open, which this platform lacks")
	}
	return readCache.Load(path, func() (Binding, error) { return decode(path) })
}

// readCache keeps each decoded binding file while it is unchanged: the
// Buzz agent and serve read every binding on each sweep.
var readCache = fsq.NewVersionCache[Binding](256)

func decode(path string) (Binding, error) {
	raw, err := fsq.ReadRegularNoFollowBounded(path, maxBindingBytes)
	if errors.Is(err, os.ErrNotExist) {
		return Binding{}, ErrNone
	}
	if err != nil {
		return Binding{}, fmt.Errorf("binding: %w", err)
	}
	var b Binding
	if err := json.Unmarshal(raw, &b); err != nil {
		return Binding{}, fmt.Errorf("binding %s: %w", path, err)
	}
	if err := b.Valid(); err != nil {
		return Binding{}, fmt.Errorf("binding %s: %v; run /amq-remote again", path, err)
	}
	return b, nil
}

// Named bindings: one per shared session, so each session has its own Buzz
// agent. They live in a bindings directory beside the legacy single binding
// file, which still reads as the
// name "default". All writes share the binding lock.

// LegacyName is the name the single legacy binding file reads as.
const LegacyName = "default"

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// overrideCheckedHook runs between the override's ancestor check and the
// creation of its missing levels; tests swap a symlink in there.
var overrideCheckedHook func()

// canonicalAncestor returns dir, or its nearest existing ancestor when dir is
// missing, after checking that it is a directory with no symlink on its path,
// owned by this user and not writable by group or others.
func canonicalAncestor(dir string) (string, error) {
	existing := dir
	fi, err := os.Lstat(existing)
	for errors.Is(err, os.ErrNotExist) && filepath.Dir(existing) != existing {
		existing = filepath.Dir(existing)
		fi, err = os.Lstat(existing)
	}
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(existing); err != nil || resolved != existing {
		return "", fmt.Errorf("%s directory %s must have no symlink on its path; refusing", EnvPath, existing)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%s directory %s is not a directory; refusing", EnvPath, existing)
	}
	if err := ownedByUser(fi); err != nil {
		return "", fmt.Errorf("%s directory %s %v; refusing", EnvPath, existing, err)
	}
	return existing, nil
}

// ValidName reports whether name can name a binding.
func ValidName(name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("binding name %q must match [a-z0-9][a-z0-9_-]{0,63}", name)
	}
	return nil
}

// SanitizeName turns free text (a handle and project) into a binding name.
func SanitizeName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-_")
	if len(out) > 64 {
		out = strings.Trim(out[:64], "-_")
	}
	if out == "" {
		return LegacyName
	}
	return out
}

// namedDir is the bindings directory, confined like the binding file.
func namedDir(create bool) (string, error) {
	path, err := confinedPath(create)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(filepath.Dir(path), bindingsDirName)
	fi, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if !create {
			return dir, nil
		}
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		fi, err = os.Lstat(dir)
	}
	if err != nil {
		return "", err
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("bindings directory %s is not a plain directory; refusing", dir)
	}
	return dir, nil
}

// WatchPaths are the binding file and the bindings directory, unchecked. A
// reader may watch them for change; it still reads through List or
// ReadNamed, which check them.
func WatchPaths() (file, dir string, err error) {
	file, err = Path()
	if err != nil {
		return "", "", err
	}
	return file, filepath.Join(filepath.Dir(file), bindingsDirName), nil
}

// bindingsDirName is the bindings directory beside the binding file.
const bindingsDirName = "bindings"

// ReadNamed returns the binding called name, or ErrNone.
func ReadNamed(name string) (Binding, error) {
	if name == LegacyName {
		if b, err := Read(); !errors.Is(err, ErrNone) {
			b.Name = LegacyName
			return b, err
		}
	}
	if err := ValidName(name); err != nil {
		return Binding{}, err
	}
	dir, err := namedDir(false)
	if err != nil {
		return Binding{}, err
	}
	b, err := read(filepath.Join(dir, name+".json"))
	if err != nil {
		return Binding{}, err
	}
	b.Name = name
	return b, nil
}

// ReadNamedIncarnation reads one binding without the decoded-record cache and
// returns a digest of the exact bytes it validated. Any file rewrite changes
// the incarnation, including a rewrite that preserves SessionIdentity.
func ReadNamedIncarnation(name string) (Binding, string, error) {
	if !noFollowSupported {
		return Binding{}, "", errors.New("the binding needs a no-follow file open, which this platform lacks")
	}
	path, err := FilePath(name)
	if name == LegacyName {
		path, err = confinedPath(false)
	}
	if err != nil {
		return Binding{}, "", err
	}
	raw, err := fsq.ReadRegularNoFollowBounded(path, maxBindingBytes)
	if err != nil {
		return Binding{}, "", err
	}
	var b Binding
	if err := json.Unmarshal(raw, &b); err != nil {
		return Binding{}, "", err
	}
	if err := b.Valid(); err != nil {
		return Binding{}, "", err
	}
	b.Name = name
	sum := sha256.Sum256(raw)
	return b, "sha256:" + hex.EncodeToString(sum[:]), nil
}

// FilePath is the file that holds the binding called name: the binding file
// for LegacyName, else <name>.json in the bindings directory. The file may
// not exist.
func FilePath(name string) (string, error) {
	if name == LegacyName {
		return Path()
	}
	if err := ValidName(name); err != nil {
		return "", err
	}
	dir, err := namedDir(false)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name+".json"), nil
}

// NameTakenError is returned by WriteNamedIf when the binding of that name is
// not one it may replace.
type NameTakenError struct{ Name string }

func (e *NameTakenError) Error() string {
	return fmt.Sprintf("binding name %q already names another session; attach with --name <unique-name>", e.Name)
}

// WriteNamed adds or replaces only the binding called b.Name.
func WriteNamed(b Binding) error { return writeNamed(b, nil) }

// WriteNamedIf writes the binding called b.Name when no binding of that name
// exists or allow accepts the one that does; otherwise it refuses with
// *NameTakenError. The check and the write share one transaction.
func WriteNamedIf(b Binding, allow func(old Binding) bool) error { return writeNamed(b, allow) }

// WriteSession writes b under the name b's own destination already holds, else
// under a name its session identity holds, else under base, else under the
// first of base-2, base-3, ... that is free or held by the same identity, and
// returns the name written and whether this session already held it (reused).
// A binding of the same identity with another
// destination is taken over only when its holder is b's own or proven ended:
// a live or unknown holder may be a concurrent session in the same place,
// which keeps its name, so uncertain state is never weakened. A name whose
// binding was pruned stays held by its identity through its tombstone (see
// PruneEnded): that identity takes it back, and no other identity takes it.
// Another session's binding is never replaced, so a session never inherits
// another session's Buzz agent, and the same session always gets back its own
// name. The choice and the write share one transaction.
func WriteSession(b Binding, base string, inspect Inspector) (name string, reused bool, err error) {
	return writeSession(b, base, inspect, false, nil, false, time.Time{})
}

// ErrDetached reports that the owner turned off the session an automatic
// writer tried to bind. An explicit attach uses WriteSession and may reattach.
var ErrDetached = errors.New("session detached by owner")

// WriteLaunchSession writes a managed launch's mailbox binding inside one
// binding transaction:
//   - An existing binding for the same destination proven live is never replaced.
//   - An existing binding with unknown liveness is kept when conversationID
//     reports the same conversation (and replaceUnknown does not force a fresh
//     replacement while the new conversation ID is still unknown); if that kept
//     binding has no holder and no app-server thread, it is written back under
//     its name with b's proven holder and any missing harness/session/config/cwd
//     fields filled in.
//   - Otherwise existing same-destination bindings (proven ended, or unknown
//     with a different conversation) are replaced under the first name, and any
//     extra same-destination bindings seen in this transaction are retired as
//     moved inside the same transaction.
//   - When writing over an ended binding or an ended tombstone for the same
//     harness and non-empty conversation, Transcript (and ConfigDir when empty)
//     are preserved before marshaling.
//   - Only when no binding exists for the destination does a detached tombstone
//     refuse with ErrDetached; an existing binding is the owner's last choice.
func WriteLaunchSession(b Binding, base string, inspect Inspector, conversationID func(Binding) string, replaceUnknown bool, lockDeadline time.Time) (name string, reused bool, err error) {
	return writeSession(b, base, inspect, true, conversationID, replaceUnknown, lockDeadline)
}

var launchLockTimeout = 5 * time.Second

func writeSession(b Binding, base string, inspect Inspector, launchMode bool, conversationID func(Binding) string, replaceUnknown bool, lockDeadline time.Time) (name string, reused bool, err error) {
	if err := ValidName(base); err != nil {
		return "", false, err
	}
	if err := b.Valid(); err != nil {
		return "", false, err
	}
	if conversationID == nil {
		conversationID = Binding.RecordedSession
	}
	id := b.SessionIdentity()
	b.Identity = id
	if b.BoundAt == "" {
		b.BoundAt = time.Now().UTC().Format(time.RFC3339)
	}
	var stopped func() bool
	if launchMode {
		deadline := lockDeadline
		if deadline.IsZero() {
			deadline = time.Now().Add(launchLockTimeout)
		}
		stopped = func() bool { return !time.Now().Before(deadline) }
	}
	err = transactUntil(stopped, func(string) error {
		dir, err := namedDir(true)
		if err != nil {
			return err
		}
		bound, _, err := scanNamed(dir)
		if err != nil {
			return err
		}
		tombs, err := scanTombstones(dir)
		if err != nil {
			return err
		}
		if launchMode {
			var sameDest []Binding
			for _, o := range bound {
				if o.Same(b) {
					sameDest = append(sameDest, o)
				}
			}
			if len(sameDest) > 0 {
				var states []State
				for _, o := range sameDest {
					st, _ := inspect(o)
					if st == Live {
						name, reused = o.Name, true
						return nil
					}
					states = append(states, st)
				}
				for i, o := range sameDest {
					if states[i] != Unknown {
						continue
					}
					oID, bID := conversationID(o), conversationID(b)
					sameConv := oID == "" || bID == "" || strings.EqualFold(oID, bID)
					if sameConv && (!replaceUnknown || b.HarnessSession != "") {
						if o.Holder.PID <= 0 && o.AppServer.Thread == "" {
							updated := o
							updated.Holder = b.Holder
							if updated.Harness == "" {
								updated.Harness = b.Harness
							}
							if updated.HarnessSession == "" {
								updated.HarnessSession = b.HarnessSession
							}
							if updated.ConfigDir == "" {
								updated.ConfigDir = b.ConfigDir
							}
							if updated.Cwd == "" {
								updated.Cwd = b.Cwd
							}
							if updated.Identity == "" {
								updated.Identity = id
							}
							if updated.BoundAt == "" {
								updated.BoundAt = b.BoundAt
							}
							updatedRaw, err := json.MarshalIndent(updated, "", "  ")
							if err != nil {
								return err
							}
							if err := writeBindingsFile(dir, o.Name+".json", updatedRaw); err != nil {
								return err
							}
						}
						name, reused = o.Name, true
						return nil
					}
				}
				inheritLaunchEvidence(&b, sameDest, conversationID)
				raw, err := json.MarshalIndent(b, "", "  ")
				if err != nil {
					return err
				}
				name, reused = sameDest[0].Name, true
				if err := writeBindingsFile(dir, name+".json", raw); err != nil {
					return err
				}
				if err := os.Remove(filepath.Join(dir, name+TombstoneSuffix)); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				for _, extra := range sameDest[1:] {
					if err := retireBindingLocked(dir, RemovedMoved, extra); err != nil {
						return err
					}
				}
				return nil
			}
			if _, off := DetachedForAutomatic(b, tombs); off {
				return ErrDetached
			}
			var endedTombs []Binding
			for _, t := range tombs {
				if t.Removed == RemovedEnded && t.Same(b) {
					endedTombs = append(endedTombs, t)
				}
			}
			inheritLaunchEvidence(&b, endedTombs, conversationID)
		}
		raw, err := json.MarshalIndent(b, "", "  ")
		if err != nil {
			return err
		}
		reusable := func(o Binding) bool {
			if o.SessionIdentity() != id {
				return false
			}
			// A mailbox identity is its destination, so it is never a
			// concurrent session, whatever spelling its root has.
			if b.Mailbox() || b.Holder.PID > 0 && o.Holder == b.Holder {
				return true
			}
			state, _ := inspect(o)
			return state == Ended
		}
		held := map[string]Binding{}
		for _, o := range bound {
			held[o.Name] = o
			if o.Same(b) && name == "" {
				name = o.Name
			}
		}
		for _, o := range bound {
			if name == "" && reusable(o) {
				name = o.Name
			}
		}
		if launchMode && name == "" {
			var best Binding
			var bestTime time.Time
			hasBest := false
			for _, t := range tombs {
				if t.Removed != RemovedEnded || t.SessionIdentity() != id {
					continue
				}
				if o, taken := held[t.Name]; taken && !reusable(o) {
					continue
				}
				tt, _ := time.Parse(time.RFC3339Nano, t.BoundAt)
				if !hasBest || tt.After(bestTime) {
					best, bestTime, hasBest = t, tt, true
				}
			}
			if hasBest {
				name = best.Name
			}
		}
		for _, t := range tombs {
			if o, taken := held[t.Name]; name == "" && t.SessionIdentity() == id && (!taken || reusable(o)) {
				name = t.Name
			}
		}
		tombOf := map[string]string{}
		for _, t := range tombs {
			tombOf[t.Name] = t.SessionIdentity()
		}
		for n := 1; name == ""; n++ {
			candidate := base
			if n > 1 {
				suffix := fmt.Sprintf("-%d", n)
				candidate = strings.TrimRight(base[:min(len(base), 64-len(suffix))], "-_") + suffix
			}
			if candidate == LegacyName {
				continue
			}
			// A file that does not read as a binding or a tombstone is
			// taken, never overwritten.
			o, taken := held[candidate]
			// Any other Lstat error means the directory cannot be read, so
			// no name is provably free: fail closed.
			_, statErr := os.Lstat(filepath.Join(dir, candidate+".json"))
			if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
				return statErr
			}
			_, tombErr := os.Lstat(filepath.Join(dir, candidate+TombstoneSuffix))
			if tombErr != nil && !errors.Is(tombErr, os.ErrNotExist) {
				return tombErr
			}
			tombID, tombed := tombOf[candidate]
			free := !taken && statErr != nil && (tombed && tombID == id || !tombed && tombErr != nil)
			if taken && reusable(o) || free {
				name = candidate
			}
		}
		_, wasBound := held[name]
		_, wasTomb := tombOf[name]
		reused = wasBound || wasTomb
		if err := writeBindingsFile(dir, name+".json", raw); err != nil {
			return err
		}
		if err := os.Remove(filepath.Join(dir, name+TombstoneSuffix)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	})
	if errors.Is(err, lock.ErrStopped) {
		return "", false, errors.New("timed out waiting for the remote binding lock")
	}
	if err != nil {
		return "", false, err
	}
	return name, reused, nil
}

// Replace writes now in place of the binding called was.Name when that
// binding is still exactly was, and reports whether it wrote, with the
// binding as written (bound_at stamped when now has none). A binding that
// changed or was removed meanwhile is left as it is. The check and the write
// share one transaction.
func Replace(was, now Binding) (Binding, bool, error) {
	if err := ValidName(was.Name); err != nil {
		return Binding{}, false, err
	}
	if err := now.Valid(); err != nil {
		return Binding{}, false, err
	}
	if now.BoundAt == "" {
		now.BoundAt = time.Now().UTC().Format(time.RFC3339)
	}
	raw, err := json.MarshalIndent(now, "", "  ")
	if err != nil {
		return Binding{}, false, err
	}
	replaced := false
	err = transact(func(string) error {
		dir, err := namedDir(false)
		if err != nil {
			return err
		}
		old, err := read(filepath.Join(dir, was.Name+".json"))
		if errors.Is(err, ErrNone) {
			return nil
		}
		if err != nil {
			return err
		}
		if old.Name = was.Name; old != was {
			return nil
		}
		if err := writeBindingsFile(dir, was.Name+".json", raw); err != nil {
			return err
		}
		replaced = true
		return nil
	})
	if !replaced {
		return Binding{}, false, err
	}
	now.Name = was.Name
	return now, true, err
}

func writeNamed(b Binding, allow func(old Binding) bool) error {
	if err := ValidName(b.Name); err != nil {
		return err
	}
	if b.Name == LegacyName {
		return fmt.Errorf("binding name %q names the single legacy binding; choose another name", LegacyName)
	}
	if err := b.Valid(); err != nil {
		return err
	}
	if b.BoundAt == "" {
		b.BoundAt = time.Now().UTC().Format(time.RFC3339)
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return transact(func(string) error {
		dir, err := namedDir(true)
		if err != nil {
			return err
		}
		if allow != nil {
			switch old, err := read(filepath.Join(dir, b.Name+".json")); {
			case errors.Is(err, ErrNone):
			case err != nil:
				return err
			case !allow(old):
				return &NameTakenError{Name: b.Name}
			}
		}
		err = writeBindingsFile(dir, b.Name+".json", raw)
		return err
	})
}

// List returns every binding, named ones sorted by name, then the legacy one.
// A binding file that cannot be read is skipped; see ListWithUnreadable.
func List() ([]Binding, error) {
	out, _, err := ListWithUnreadable()
	return out, err
}

// ListWithUnreadable is List with the paths of the binding files that it
// skipped, for a caller that must not take such a session as disconnected.
func ListWithUnreadable() (out []Binding, unreadable []string, err error) {
	dir, err := namedDir(false)
	if err != nil {
		return nil, nil, err
	}
	out, unreadable, err = scanNamed(dir)
	if err != nil {
		return nil, nil, err
	}
	b, err := Read()
	switch {
	case err == nil:
		// ReadNamed reads the legacy binding as the one called LegacyName.
		out = slices.DeleteFunc(out, func(o Binding) bool { return o.Name == LegacyName })
		b.Name = LegacyName
		out = append(out, b)
	case !errors.Is(err, ErrNone):
		path, err := Path()
		if err != nil {
			return nil, nil, err
		}
		unreadable = append(unreadable, path)
	}
	return out, unreadable, nil
}

// TombstoneSuffix names the tombstone a removed binding leaves:
// <name>.ended.json, the binding as it was when it was removed.
const TombstoneSuffix = ".ended.json"

// IsTombstone reports whether a file name in the bindings directory is a
// tombstone. A tombstone is never a binding, so it is no evidence that a
// session is bound: every reader of the directory skips it.
func IsTombstone(fileName string) bool { return strings.HasSuffix(fileName, TombstoneSuffix) }

// PruneEnded removes every binding whose session inspect proves ended and
// returns the names removed. Each binding is checked as read under the
// binding lock, so a session that attached again meanwhile is kept, and an
// unknown one is kept too. Like every removal, it leaves tombstones (see
// Retire).
func PruneEnded(inspect Inspector) ([]string, error) {
	return Retire(RemovedEnded, func(b Binding) bool {
		state, _ := inspect(b)
		return state == Ended
	})
}

// Retire removes every binding match accepts, as read under the binding lock,
// and returns the names removed. A named binding is replaced by its tombstone,
// which keeps its name held by its session identity, so a later session never
// inherits the removed session's Buzz agent through a freed name. The
// tombstone, which records why (one of the Removed values), is written
// before the binding is removed, so a reader that finds the binding gone
// finds the reason too; a stop between the two leaves the binding bound.
// Tombstones are never removed. Their number is bounded by the
// distinct session identities, and an identity derived from a target (a link
// share, or a native session whose working directory is unknown) names a
// process, so each such session leaves one. The legacy single binding has no
// name to hold and is deleted.
func Retire(why string, match func(Binding) bool) ([]string, error) {
	removed, _, err := retire(why, match, nil)
	return removed, err
}

// Detach retires every binding match accepts as detached, and in the same
// transaction turns each tombstone ended accepts that records an end into a
// detached one, so a session whose binding was already pruned is turned off
// too and is never bound again by itself. It returns the names of the
// bindings removed and of the tombstones turned off.
func Detach(match, ended func(Binding) bool) (removed, keptOff []string, err error) {
	return retire(RemovedDetached, match, ended)
}

func retire(why string, match, ended func(Binding) bool) (removed, keptOff []string, err error) {
	err = transact(func(path string) error {
		dir, err := namedDir(false)
		if err != nil {
			return err
		}
		bound, _, err := scanNamed(dir)
		if err != nil {
			return err
		}
		for _, b := range bound {
			if !match(b) {
				continue
			}
			if err := retireBindingLocked(dir, why, b); err != nil {
				return err
			}
			removed = append(removed, b.Name)
		}
		if ended != nil {
			tombs, err := scanTombstones(dir)
			if err != nil {
				return err
			}
			for _, t := range tombs {
				if t.Removed != RemovedEnded || !ended(t) {
					continue
				}
				t.Removed = RemovedDetached
				raw, err := json.MarshalIndent(t, "", "  ")
				if err != nil {
					return err
				}
				if err := writeBindingsFile(dir, t.Name+TombstoneSuffix, raw); err != nil {
					return err
				}
				keptOff = append(keptOff, t.Name)
			}
		}
		if b, err := read(path); err == nil {
			if b.Name = LegacyName; match(b) {
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				removed = append(removed, LegacyName)
			}
		}
		return nil
	})
	return removed, keptOff, err
}

func inheritLaunchEvidence(dst *Binding, priors []Binding, conversationID func(Binding) string) {
	if dst == nil || dst.Harness == "" || (dst.Transcript != "" && dst.ConfigDir != "") {
		return
	}
	dstID := conversationID(*dst)
	if dstID == "" {
		return
	}
	for _, p := range priors {
		if p.Harness != dst.Harness {
			continue
		}
		pID := conversationID(p)
		if pID == "" || !strings.EqualFold(pID, dstID) {
			continue
		}
		if dst.Transcript == "" && p.Transcript != "" {
			dst.Transcript = p.Transcript
		}
		if dst.ConfigDir == "" && p.ConfigDir != "" {
			dst.ConfigDir = p.ConfigDir
		}
		if dst.Transcript != "" && dst.ConfigDir != "" {
			return
		}
	}
}

// SupersedeDetached marks older detached tombstones for b's mailbox as moved
// inside one binding transaction after an explicit attach, so a later prune of
// the new binding does not let an older detach win again.
func SupersedeDetached(b Binding) error {
	if !b.Mailbox() {
		return nil
	}
	return transact(func(string) error {
		dir, err := namedDir(false)
		if err != nil {
			return err
		}
		tombs, err := scanTombstones(dir)
		if err != nil {
			return err
		}
		for _, t := range tombs {
			if t.Removed != RemovedDetached || !t.Same(b) {
				continue
			}
			t.Removed = RemovedMoved
			raw, err := json.MarshalIndent(t, "", "  ")
			if err != nil {
				return err
			}
			if err := writeBindingsFile(dir, t.Name+TombstoneSuffix, raw); err != nil {
				return err
			}
		}
		return nil
	})
}

func retireBindingLocked(dir, why string, old Binding) error {
	old.Removed = why
	raw, err := json.MarshalIndent(old, "", "  ")
	if err != nil {
		return err
	}
	if err := writeBindingsFile(dir, old.Name+TombstoneSuffix, raw); err != nil {
		return err
	}
	return os.Remove(filepath.Join(dir, old.Name+".json"))
}

// DetachedFor reports whether the owner turned b's session off, and the
// name of the tombstone that says so: a tombstone that detach left which
// records the same session as b (a resumed session is the same session),
// or whose holder is b's (another session in that process is still off).
func DetachedFor(b Binding, tombs []Binding) (string, bool) {
	for _, t := range tombs {
		if t.Removed != RemovedDetached {
			continue
		}
		if t.RecordedSession() != "" && t.RecordedSession() == b.RecordedSession() ||
			t.Holder.PID > 0 && t.Holder == b.Holder {
			return t.Name, true
		}
	}
	return "", false
}

// DetachedForAutomatic also treats the same mailbox destination as detached.
// Unlike the approval hook, a launch binds that destination itself rather than
// a newly discovered harness process.
func DetachedForAutomatic(b Binding, tombs []Binding) (string, bool) {
	if b.Mailbox() {
		for _, t := range tombs {
			if t.Removed == RemovedDetached && t.Same(b) {
				return t.Name, true
			}
		}
	}
	return DetachedFor(b, tombs)
}

// ReviveEnded writes b under the name of the tombstone tomb, as read, and
// removes that tombstone, when under the binding lock the tombstone is still
// exactly tomb, it records an end, and no binding holds the name. It
// reports whether it wrote. A tombstone of any other reason is never
// removed.
func ReviveEnded(tomb, b Binding) (bool, error) {
	if err := ValidName(tomb.Name); err != nil {
		return false, err
	}
	if tomb.Removed != RemovedEnded {
		return false, nil
	}
	if err := b.Valid(); err != nil {
		return false, err
	}
	b.Removed, b.Identity = "", b.SessionIdentity()
	if b.BoundAt == "" {
		b.BoundAt = time.Now().UTC().Format(time.RFC3339)
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return false, err
	}
	wrote := false
	err = transact(func(string) error {
		dir, err := namedDir(false)
		if err != nil {
			return err
		}
		cur, err := read(filepath.Join(dir, tomb.Name+TombstoneSuffix))
		if errors.Is(err, ErrNone) {
			return nil
		}
		if err != nil {
			return err
		}
		if cur.Name = tomb.Name; cur != tomb {
			return nil
		}
		if _, err := os.Lstat(filepath.Join(dir, tomb.Name+".json")); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := writeBindingsFile(dir, tomb.Name+".json", raw); err != nil {
			return err
		}
		wrote = true
		return os.Remove(filepath.Join(dir, tomb.Name+TombstoneSuffix))
	})
	return wrote, err
}

// Tombstones returns the binding each tombstone recorded, named by its
// binding name and sorted by it.
func Tombstones() ([]Binding, error) {
	dir, err := namedDir(false)
	if err != nil {
		return nil, err
	}
	return scanTombstones(dir)
}

// scanTombstones reads the tombstones in dir, sorted by name. A file that
// does not read as a binding is skipped.
func scanTombstones(dir string) ([]Binding, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var out []Binding
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), TombstoneSuffix)
		if !IsTombstone(e.Name()) || e.IsDir() || ValidName(name) != nil {
			continue
		}
		b, err := read(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		b.Name = name
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// scanNamed reads the named bindings in dir, sorted by name, and returns the
// paths of the files that do not read as a binding.
func scanNamed(dir string) (out []Binding, unreadable []string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), ".json")
		if e.IsDir() || IsTombstone(e.Name()) || name == e.Name() || ValidName(name) != nil {
			continue
		}
		path := filepath.Join(dir, e.Name())
		b, err := read(path)
		if errors.Is(err, ErrNone) {
			continue // removed since the listing
		}
		if err != nil {
			unreadable = append(unreadable, path)
			continue
		}
		b.Name = name
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, unreadable, nil
}
