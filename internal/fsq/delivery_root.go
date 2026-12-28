package fsq

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const deliveryRootChangedRemedy = "re-run the command against the current root"

// ErrDeliveryRootChanged reports that an authorized directory was replaced
// through its ambient path after the capability was opened.
var ErrDeliveryRootChanged = errors.New("delivery root changed after authorization")

// DeliveryRootIdentity is an opaque physical-identity snapshot taken at the
// authorization boundary and consumed when the directory capability is opened.
type DeliveryRootIdentity struct {
	info os.FileInfo
}

// DeliveryRoot is an authorized, pinned filesystem capability for one AMQ
// tree. All delivery paths are resolved relative to the open directory rather
// than by reopening Base through the ambient filesystem namespace.
type DeliveryRoot struct {
	base       string
	queueRoot  string // Original queue retained across child and batch capabilities.
	root       *os.Root
	identity   os.FileInfo
	batchLease *pinnedBatchLease
	borrowed   bool

	syncDirForTest func(string) error
	// readRegularNoFollowForTest, when set, intercepts ReadRegularNoFollow.
	readRegularNoFollowForTest func(name string) ([]byte, error)
	// appendLedgerLineForTest, when set, intercepts AppendLedgerLine
	// (fault-injection hook for out-of-package regression tests that must
	// fail a ledger append deterministically; nil is the normal path).
	appendLedgerLineForTest func(dir, filename string, data []byte) (bool, error)
}

type pinnedBatchLease struct {
	active atomic.Bool
}

// DirectChildExistsError is returned when CreateDirectChildExclusive finds the
// name already present.
type DirectChildExistsError struct {
	Name string
}

func (e *DirectChildExistsError) Error() string {
	return fmt.Sprintf("direct child %q already exists", e.Name)
}

// SetSyncDirFaultForTest replaces this root's directory-sync implementation
// with fn (nil restores the platform sync). Existing fsq tests reach the
// unexported field directly; this exported hook exists for out-of-package
// regression tests (amqio) that must force a CommittedDurabilityError from a
// committed delivery. Install it right after OpenDeliveryRoot, before any
// delivery, and keep it deterministic (no sleeps, no goroutines).
func (r *DeliveryRoot) SetSyncDirFaultForTest(fn func(dir string) error) {
	r.syncDirForTest = fn
}

// SetAppendFaultForTest intercepts AppendLedgerLine on this root (fault
// injection for out-of-package regression tests; nil restores the normal
// path).
func (r *DeliveryRoot) SetAppendFaultForTest(fn func(dir, filename string, data []byte) (bool, error)) {
	r.appendLedgerLineForTest = fn
}

// SetReadRegularNoFollowFaultForTest intercepts ReadRegularNoFollow on this
// root (fault-injection hook for out-of-package regression tests that must
// force a read failure deterministically; nil restores the normal path).
func (r *DeliveryRoot) SetReadRegularNoFollowFaultForTest(fn func(name string) ([]byte, error)) {
	r.readRegularNoFollowForTest = fn
}

// SetPackageSyncDirFaultForTest installs a process-wide directory-sync fault
// that applies to every directory sync in this process: ambient SyncDir
// and every DeliveryRoot, including handles the test does not own. dir is
// always an absolute path (a DeliveryRoot passes its base joined with the
// root-relative name). An instance fault set with
// SetSyncDirFaultForTest takes precedence. It returns the restore func.
func SetPackageSyncDirFaultForTest(fn func(dir string) error) (restore func()) {
	prev := packageSyncDirFaultForTest
	packageSyncDirFaultForTest = fn
	return func() { packageSyncDirFaultForTest = prev }
}

// stateBatchOpenCollisionForTest prepares one staged temp name so its real
// O_EXCL open fails. The test owns that file and proves cleanup does not
// remove a file this batch never created.
var stateBatchOpenCollisionForTest func(name string) error

// syncDirPlatformFaultForTest overrides DeliveryRoot platform directory syncs
// before unsupported-error mapping; tests save and restore the nil default.
var syncDirPlatformFaultForTest func() error

// packageFileSyncFaultForTest, when set, makes every file-content sync in this
// package (syncFile) fail with the injected error (out-of-package regression hook
// for durability barriers that must prove a claim file is fsynced before
// publishing; nil is the normal path).
var packageFileSyncFaultForTest func() error

// SetPackageFileSyncFaultForTest installs a process-wide file-sync fault
// that applies to every file-content sync fsq makes in this process.
// Restore with a nil fn in t.Cleanup.
func SetPackageFileSyncFaultForTest(fn func() error) {
	packageFileSyncFaultForTest = fn
}

// beforeCreateDirectChildExclusiveForTest runs after VerifyBase and before
// Mkdir so tests can inject a racing creator.
var beforeCreateDirectChildExclusiveForTest func(r *DeliveryRoot, name string)

// beforePublishInitializedDirectChildForTest runs after staging is complete and
// the final name is confirmed absent, immediately before publication.
var beforePublishInitializedDirectChildForTest func(r *DeliveryRoot, name string)
var afterPublishInitializedDirectChildForTest func(r *DeliveryRoot, name string)

// SnapshotDeliveryRoot captures the physical directory identity at the
// authorization boundary. The snapshot is intentionally opaque so callers
// cannot forge or reinterpret it.
func SnapshotDeliveryRoot(base string) (DeliveryRootIdentity, error) {
	abs, err := filepath.Abs(base)
	if err != nil {
		return DeliveryRootIdentity{}, fmt.Errorf("resolve delivery root %q: %w", base, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return DeliveryRootIdentity{}, fmt.Errorf("stat delivery root %s: %w", abs, err)
	}
	if !info.IsDir() {
		return DeliveryRootIdentity{}, fmt.Errorf("delivery root is not a directory: %s", abs)
	}
	return DeliveryRootIdentity{info: info}, nil

}

// FileInfo returns the captured identity for comparison with an existing
// platform identity token. Filesystem operations cannot be performed through
// this value.
func (i DeliveryRootIdentity) FileInfo() os.FileInfo {
	return i.info
}

// OpenDeliveryRoot opens base once and proves the opened directory is the same
// physical object authorized by expected. Subsequent operations are pinned to
// that handle and never reopen base through the ambient namespace.
func OpenDeliveryRoot(base string, expected DeliveryRootIdentity) (*DeliveryRoot, error) {
	if expected.info == nil {
		return nil, fmt.Errorf("missing authorized delivery root identity")
	}
	abs, err := filepath.Abs(base)
	if err != nil {
		return nil, fmt.Errorf("resolve delivery root %q: %w", base, err)
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, fmt.Errorf("open delivery root %s: %w", abs, err)
	}
	identity, err := root.Stat(".")
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("stat delivery root %s: %w", abs, err)
	}
	if !identity.IsDir() {
		_ = root.Close()
		return nil, fmt.Errorf("delivery root is not a directory: %s", abs)
	}
	if !os.SameFile(expected.info, identity) {
		_ = root.Close()
		return nil, fmt.Errorf("%w between authorization and capability open: %s", ErrDeliveryRootChanged, abs)
	}
	return &DeliveryRoot{queueRoot: abs, base: abs, root: root, identity: identity}, nil
}

func (r *DeliveryRoot) Close() error {
	if r == nil || r.root == nil {
		return nil
	}
	if r.borrowed {
		return nil
	}
	return r.root.Close()
}

// Base returns the authorized path for diagnostics only. Filesystem operations
// must stay relative to the pinned root.
func (r *DeliveryRoot) Base() string {
	if r == nil {
		return ""
	}
	return r.base
}

func (r *DeliveryRoot) queueBase() string {
	if r == nil || r.queueRoot == "" {
		return r.Base()
	}
	return r.queueRoot
}

// FileInfo returns the physical directory snapshot captured when this root
// capability was opened. Callers may derive an opaque identity token from it;
// filesystem operations must still use the pinned capability.
func (r *DeliveryRoot) FileInfo() os.FileInfo {
	if r == nil {
		return nil
	}
	return r.identity
}

// OpenOrCreateDirectChild pins one direct, non-symlink child directory beneath
// the authorized root. The before/open/after identity checks prevent a child
// swapped during validation from redirecting later writes through a symlink.
func (r *DeliveryRoot) OpenOrCreateDirectChild(name string, perm os.FileMode) (*DeliveryRoot, error) {
	release, guardErr := guardWrite(r.queueBase())
	if guardErr != nil {
		return nil, guardErr
	}
	defer release()
	if r == nil || r.root == nil {
		return nil, fmt.Errorf("delivery root is closed")
	}
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name {
		return nil, fmt.Errorf("invalid direct child name %q", name)
	}
	if err := r.VerifyBase(); err != nil {
		return nil, err
	}

	before, err := r.root.Lstat(name)
	if os.IsNotExist(err) {
		if err := r.root.Mkdir(name, perm); err != nil {
			return nil, err
		}
		before, err = r.root.Lstat(name)
	}
	if err != nil {
		return nil, err
	}
	if !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%q is not a direct directory under delivery root", name)
	}

	return r.pinDirectChild(name, before)
}

// CreateDirectChildExclusive creates one direct, non-symlink child directory
// and fails if the name already exists. Session create uses this so a racing
// creator cannot silently open an existing session.
func (r *DeliveryRoot) CreateDirectChildExclusive(name string, perm os.FileMode) (*DeliveryRoot, error) {
	release, guardErr := guardWrite(r.queueBase())
	if guardErr != nil {
		return nil, guardErr
	}
	defer release()
	if r == nil || r.root == nil {
		return nil, fmt.Errorf("delivery root is closed")
	}
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name {
		return nil, fmt.Errorf("invalid direct child name %q", name)
	}
	if err := r.VerifyBase(); err != nil {
		return nil, err
	}
	if beforeCreateDirectChildExclusiveForTest != nil {
		beforeCreateDirectChildExclusiveForTest(r, name)
	}
	if err := r.root.Mkdir(name, perm); err != nil {
		if os.IsExist(err) {
			return nil, &DirectChildExistsError{Name: name}
		}
		return nil, err
	}
	before, err := r.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%q is not a direct directory under delivery root", name)
	}
	child, err := r.pinDirectChild(name, before)
	if err != nil {
		return nil, err
	}
	if err := child.SyncDir("."); err != nil {
		return child, &CommittedDurabilityError{FinalPath: child.Base(), Err: err}
	}
	if err := r.SyncDir("."); err != nil {
		return child, &CommittedDurabilityError{FinalPath: child.Base(), Err: err}
	}
	return child, nil
}

// PublishInitializedDirectChildExclusive builds a direct child under a hidden
// sibling name and publishes it only after initialize succeeds. Publication
// uses the platform's no-replace primitive, so even an uncooperative racing
// creator can never be overwritten.
func (r *DeliveryRoot) PublishInitializedDirectChildExclusive(name string, perm os.FileMode, initialize func(*DeliveryRoot) error) (*DeliveryRoot, error) {
	release, guardErr := guardWrite(r.queueBase())
	if guardErr != nil {
		return nil, guardErr
	}
	defer release()
	if r == nil || r.root == nil {
		return nil, fmt.Errorf("delivery root is closed")
	}
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name {
		return nil, fmt.Errorf("invalid direct child name %q", name)
	}
	if initialize == nil {
		return nil, fmt.Errorf("direct child initializer is missing")
	}
	if err := r.VerifyBase(); err != nil {
		return nil, err
	}
	if _, err := r.root.Lstat(name); err == nil {
		return nil, &DirectChildExistsError{Name: name}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, fmt.Errorf("generate direct child staging name: %w", err)
	}
	stagingName := ".amq-session-" + hex.EncodeToString(random[:])
	if err := r.root.Mkdir(stagingName, perm); err != nil {
		return nil, err
	}
	published := false
	defer func() {
		if !published {
			_ = r.root.RemoveAll(stagingName)
		}
	}()
	stagingInfo, err := r.root.Lstat(stagingName)
	if err != nil {
		return nil, err
	}
	staging, err := r.pinDirectChild(stagingName, stagingInfo)
	if err != nil {
		return nil, err
	}
	keepStagingOpen := false
	defer func() {
		if !keepStagingOpen {
			_ = staging.Close()
		}
	}()
	if err := initialize(staging); err != nil {
		return nil, err
	}
	if err := staging.VerifyBase(); err != nil {
		return nil, err
	}
	if err := syncInitializedTree(staging, "."); err != nil {
		return nil, err
	}
	if _, err := r.root.Lstat(name); err == nil {
		return nil, &DirectChildExistsError{Name: name}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if beforePublishInitializedDirectChildForTest != nil {
		beforePublishInitializedDirectChildForTest(r, name)
	}
	if err := r.renameDirectChildNoReplace(stagingName, name); err != nil {
		if _, statErr := r.root.Lstat(name); statErr == nil {
			return nil, &DirectChildExistsError{Name: name}
		}
		return nil, err
	}
	published = true
	staging.base = filepath.Join(r.base, name)
	keepStagingOpen = true
	if afterPublishInitializedDirectChildForTest != nil {
		afterPublishInitializedDirectChildForTest(r, name)
	}
	after, err := r.root.Lstat(name)
	if err != nil {
		return staging, &CommittedDurabilityError{FinalPath: staging.Base(), Err: fmt.Errorf("inspect published direct child: %w", err)}
	}
	if !after.IsDir() || after.Mode()&os.ModeSymlink != 0 || !os.SameFile(stagingInfo, after) {
		return staging, &CommittedDurabilityError{FinalPath: staging.Base(), Err: fmt.Errorf("published direct child %q changed identity", name)}
	}
	if err := r.SyncDir("."); err != nil {
		return staging, &CommittedDurabilityError{FinalPath: staging.Base(), Err: err}
	}
	return staging, nil
}

func syncInitializedTree(root *DeliveryRoot, name string) error {
	entries, err := root.ReadDir(name)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("initialized child contains symlink %q", filepath.Join(name, entry.Name()))
		}
		if !entry.IsDir() {
			continue
		}
		if err := syncInitializedTree(root, filepath.Join(name, entry.Name())); err != nil {
			return err
		}
	}
	return root.SyncDir(name)
}

func (r *DeliveryRoot) pinDirectChild(name string, before os.FileInfo) (*DeliveryRoot, error) {
	childRoot, err := r.root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := childRoot.Stat(".")
	if err != nil {
		_ = childRoot.Close()
		return nil, err
	}
	after, err := r.root.Lstat(name)
	if err != nil {
		_ = childRoot.Close()
		return nil, err
	}
	if !after.IsDir() || after.Mode()&os.ModeSymlink != 0 ||
		!os.SameFile(before, after) || !os.SameFile(after, opened) {
		_ = childRoot.Close()
		return nil, fmt.Errorf("direct child %q changed while opening", name)
	}

	return &DeliveryRoot{
		base:       filepath.Join(r.base, name),
		queueRoot:  r.queueBase(),
		root:       childRoot,
		identity:   opened,
		batchLease: r.batchLease,
	}, nil
}

// OpenDirectChild pins one existing direct, non-symlink child directory beneath
// the authorized root without creating it.
func (r *DeliveryRoot) OpenDirectChild(name string) (*DeliveryRoot, error) {
	if r == nil || r.root == nil {
		return nil, fmt.Errorf("delivery root is closed")
	}
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name {
		return nil, fmt.Errorf("invalid direct child name %q", name)
	}
	if err := r.VerifyBase(); err != nil {
		return nil, err
	}
	before, err := r.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%q is not a direct directory under delivery root", name)
	}
	childRoot, err := r.root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := childRoot.Stat(".")
	if err != nil {
		_ = childRoot.Close()
		return nil, err
	}
	after, err := r.root.Lstat(name)
	if err != nil {
		_ = childRoot.Close()
		return nil, err
	}
	if !after.IsDir() || after.Mode()&os.ModeSymlink != 0 ||
		!os.SameFile(before, after) || !os.SameFile(after, opened) {
		_ = childRoot.Close()
		return nil, fmt.Errorf("direct child %q changed while opening", name)
	}
	return &DeliveryRoot{
		base:       filepath.Join(r.base, name),
		queueRoot:  r.queueBase(),
		root:       childRoot,
		identity:   opened,
		batchLease: r.batchLease,
	}, nil
}

// WithPinnedBatch verifies the ambient root identity once, then runs one
// finite operation entirely through the already-open directory capability.
// Renaming or replacing the lexical base after the callback starts cannot
// redirect any batch filesystem operation to another tree.
//
// The borrowed root and any direct children opened from it expire when the
// callback returns. Closing the borrowed root is a no-op; owned child roots
// remain closeable after expiry.
func (r *DeliveryRoot) WithPinnedBatch(fn func(*DeliveryRoot) error) error {
	if fn == nil {
		return fmt.Errorf("pinned delivery batch callback is nil")
	}
	if err := r.VerifyBase(); err != nil {
		return err
	}
	lease := &pinnedBatchLease{}
	lease.active.Store(true)
	defer lease.active.Store(false)
	batch := &DeliveryRoot{
		base:           r.base,
		queueRoot:      r.queueBase(),
		root:           r.root,
		identity:       r.identity,
		batchLease:     lease,
		borrowed:       true,
		syncDirForTest: r.syncDirForTest,
	}
	return fn(batch)
}

// EnsureRootDirs creates the queue-level layout through the pinned root
// capability.
func (r *DeliveryRoot) EnsureRootDirs() error {
	if err := r.VerifyBase(); err != nil {
		return err
	}
	// Queue-level provisioning: sync what we create.
	return r.mkdirAllSynced(syncIfCreated, "agents", "threads", "meta")
}

// EnsureAgentDirs creates one agent's mailbox layout through the pinned root
// capability.
func (r *DeliveryRoot) EnsureAgentDirs(agent string) error {
	return r.ensureAgentDirs(agent, syncIfCreated)
}

// EnsureAgentDirsSynced re-syncs all ancestors before publishing a mailbox,
// even on retry after an interruption between creation and sync.
func (r *DeliveryRoot) EnsureAgentDirsSynced(agent string) error {
	return r.ensureAgentDirs(agent, syncAlways)
}

func (r *DeliveryRoot) ensureAgentDirs(agent string, mode durability) error {
	dirs, err := r.mailboxDirs("", agent)
	if err != nil {
		return err
	}
	return r.mkdirAllSynced(mode, dirs...)
}

// EnsureAgentDirsTransfer provisions only the prepared mailbox while the
// destination holds its control lock and the transfer fence is closed.
// Ordinary writers must use EnsureAgentDirs or EnsureAgentDirsSynced.
func (r *DeliveryRoot) EnsureAgentDirsTransfer(session, agent string) error {
	if session != "" && (!handleRe.MatchString(session) || BaseOwnsDirName(session)) {
		return fmt.Errorf("invalid mailbox session %q", session)
	}
	dirs, err := r.mailboxDirs(session, agent)
	if err != nil {
		return err
	}
	return r.mkdirAllSyncedHeld(syncAlways, dirs...)
}

func (r *DeliveryRoot) mailboxDirs(session, agent string) ([]string, error) {
	if err := ValidateHandle(agent); err != nil {
		return nil, err
	}
	if err := r.VerifyBase(); err != nil {
		return nil, err
	}
	dirs := make([]string, 0, len(requiredMailboxLeaves))
	for _, leaf := range requiredMailboxLeaves {
		dirs = append(dirs, filepath.Join(session, MailboxRootRelativePath(agent, leaf)))
	}
	return dirs, nil
}

// EnsureAgentDir creates exactly one mailbox leaf for an agent through the
// pinned root capability. Writers that own a single leaf (for example the
// notification-attempt ledger under receipts) use this instead of
// EnsureAgentDirs so a routine write never recreates inbox or DLQ components
// an operator or repair path deliberately removed or replaced. Mailbox
// provisioning stays explicit: init, coop, and launch own EnsureAgentDirs.
func (r *DeliveryRoot) EnsureAgentDir(agent string, leaf MailboxLeaf) error {
	if err := ValidateHandle(agent); err != nil {
		return err
	}
	if err := r.VerifyBase(); err != nil {
		return err
	}
	return r.mkdirAllSynced(syncIfCreated, MailboxRootRelativePath(agent, leaf))
}

// LayoutState classifies a pinned root's top-level queue layout.
type LayoutState int

const (
	// LayoutInitialized: agents/ exists as a real directory — the minimum
	// evidence that this tree is (or is becoming) an AMQ queue.
	LayoutInitialized LayoutState = iota
	// LayoutEmpty: the root directory has no entries at all.
	LayoutEmpty
	// LayoutForeign: the root has entries but no agents/ directory — it is
	// some other directory, not a queue.
	LayoutForeign
)

// ClassifyLayout inspects the pinned root without writes and reports whether
// it is an initialized queue, an empty directory, or a foreign tree. An
// agents/ entry that is not a real directory (symlink, file) is a hostile
// shape and fails closed with an error.
func (r *DeliveryRoot) ClassifyLayout() (LayoutState, error) {
	entries, err := r.ReadDir(".")
	if err != nil {
		return LayoutForeign, err
	}
	if len(entries) == 0 {
		return LayoutEmpty, nil
	}
	for _, entry := range entries {
		if entry.Name() != "agents" {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			return LayoutForeign, fmt.Errorf(
				"agents entry at %s is not a real directory; refusing to treat this tree as a queue root",
				r.displayPath("agents"),
			)
		}
		return LayoutInitialized, nil
	}
	return LayoutForeign, nil
}

// VerifyBase reports a lexical alias change after authorization. The open root
// remains the security boundary even if an alias changes immediately after
// this check; this verification makes a detected swap fail closed instead of
// silently delivering into the formerly named tree.
func (r *DeliveryRoot) VerifyBase() error {
	if r == nil || r.root == nil {
		return fmt.Errorf("delivery root is closed")
	}
	if r.batchLease != nil {
		if !r.batchLease.active.Load() {
			return fmt.Errorf("pinned delivery batch expired")
		}
		return nil
	}
	current, err := os.Stat(r.base)
	if err != nil {
		return fmt.Errorf(
			"%w: %s: %w; %s",
			ErrDeliveryRootChanged,
			r.base,
			err,
			deliveryRootChangedRemedy,
		)
	}
	if !os.SameFile(r.identity, current) {
		return fmt.Errorf(
			"%w: %s; %s",
			ErrDeliveryRootChanged,
			r.base,
			deliveryRootChangedRemedy,
		)
	}
	return nil
}

func (r *DeliveryRoot) displayPath(name string) string {
	return filepath.Join(r.base, name)
}

// DisplayPath returns the diagnostic path for a root-relative name. The result
// must not be used for filesystem I/O.
func (r *DeliveryRoot) DisplayPath(name string) string {
	return r.displayPath(name)
}

func (r *DeliveryRoot) dirExists(name string) bool {
	info, err := r.root.Stat(name)
	return err == nil && info.IsDir()
}

// durability says how hard mkdirAllSynced must work to make a tree durable.
// The two callers are genuinely different, and collapsing them costs either
// correctness or a queue-global fsync on a hot path.
type durability int

const (
	// syncIfCreated syncs the ancestor chain only when this call actually
	// created a directory. A routine internal write owes durability for what
	// it made and nothing more. The notification-attempt ledger appends
	// through this path thousands of times against a mailbox that already
	// exists; making it fsync the shared queue root every time would turn a
	// path designed to not serialize among appenders into a queue-global
	// barrier.
	syncIfCreated durability = iota
	// syncAlways re-syncs the chain on every call, created or not. The caller
	// is about to ACKNOWLEDGE something to someone else, so it may not assume
	// an earlier call finished making this tree durable: that call may have
	// created a level and died before syncing its parent, leaving a directory
	// that Stat can see and power loss can still take. Stat proves existence,
	// never durability.
	syncAlways
)

// mkdirAllSynced creates every dir (and its missing ancestors) through the
// pinned root, then makes the resulting tree durable: it fsyncs each directory
// that owns an entry on the way to a dir, up to and including the pinned root.
// Delivery writes fsync the message file and its leaf directory; without the
// ancestor syncs, a crash right after a first-contact delivery can still lose
// the whole mailbox tree along with the message it committed.
//
// Pass the directories of one logical mailbox together. A failed sync is
// reported as a plain error: nothing is committed at a leaf yet, so the
// caller's staging cleanup still applies.
func (r *DeliveryRoot) mkdirAllSynced(mode durability, dirs ...string) error {
	release, guardErr := guardWrite(r.queueBase())
	if guardErr != nil {
		return guardErr
	}
	defer release()
	return r.mkdirAllSyncedHeld(mode, dirs...)
}

func (r *DeliveryRoot) mkdirAllSyncedHeld(mode durability, dirs ...string) error {
	created := false
	for _, dir := range dirs {
		made, err := r.mkdirHeld(dir)
		if err != nil {
			return err
		}
		created = created || made
	}
	if !created && mode == syncIfCreated {
		return nil
	}
	// Create everything first, then sync each shared ancestor once. Siblings
	// of one mailbox (inbox/tmp and inbox/new, or all seven leaves) share
	// nearly the whole chain, and a per-directory walk would fsync the same
	// levels over and over — and would sync a parent while a later sibling
	// below it still had no durable entry.
	synced := make(map[string]bool, 8)
	for _, dir := range dirs {
		// ancestorChain owns the reasoning: every directory that holds an
		// entry on the way to dir, up to and including the pinned root, on
		// every call.
		for _, d := range ancestorChain(dir, ".") {
			if synced[d] {
				continue
			}
			if err := r.syncDir(d); err != nil {
				return fmt.Errorf("sync mailbox ancestor %s: %w", d, err)
			}
			synced[d] = true
		}
	}
	return nil
}

// mkdirHeld creates dir and its missing ancestors below the pinned root.
// Each level is created and opened as a direct child of its held parent, and
// a level that is a symbolic link, is not a directory, or is replaced while
// it is opened is refused. It reports whether it created a level.
//
// A regular file where a mailbox directory must be is a corrupt layout, not a
// missing level. Delivery runs this before it stages anything, so a
// multi-recipient delivery fails whole, never partially committed.
func (r *DeliveryRoot) mkdirHeld(dir string) (created bool, err error) {
	clean := filepath.Clean(dir)
	if clean == "." {
		return false, nil
	}
	parent := r.root
	defer func() {
		if parent != r.root {
			_ = parent.Close()
		}
	}()
	parts := strings.Split(filepath.ToSlash(clean), "/")
	for i, name := range parts {
		rel := filepath.Join(parts[:i+1]...)
		info, err := parent.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			mkdirErr := parent.Mkdir(name, 0o700)
			if mkdirErr == nil {
				created = true
			} else if !errors.Is(mkdirErr, fs.ErrExist) {
				return created, fmt.Errorf("create mailbox path %s: %w", rel, mkdirErr)
			}
			info, err = parent.Lstat(name)
		}
		if err != nil {
			return created, fmt.Errorf("stat %s: %w", rel, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return created, fmt.Errorf("mailbox path %s is a symbolic link", rel)
		}
		if !info.IsDir() {
			return created, fmt.Errorf("mailbox path %s exists and is not a directory", rel)
		}
		// OpenRoot follows a link put in place after the Lstat above; the
		// identity check refuses whatever it opened instead.
		child, err := parent.OpenRoot(name)
		if err != nil {
			return created, fmt.Errorf("open mailbox path %s: %w", rel, err)
		}
		childInfo, err := child.Stat(".")
		if err == nil && !os.SameFile(info, childInfo) {
			err = fmt.Errorf("mailbox path %s changed during creation", rel)
		}
		if err != nil {
			_ = child.Close()
			return created, err
		}
		if parent != r.root {
			_ = parent.Close()
		}
		parent = child
	}
	return created, nil
}

// CreateExclusiveFile writes a root-relative regular file and refuses if the
// path already exists. Callers that treat existence as idempotence must check
// os.ErrExist rather than replacing the file.
func (r *DeliveryRoot) CreateExclusiveFile(relPath string, data []byte, perm os.FileMode) error {
	return r.CreateExclusiveStream(relPath, perm, func(w io.Writer) error { return writeAll(w, data) })
}

// CreateExclusiveStream streams and syncs a new file below the pinned root.
// As with CreateExclusiveFile, the caller owns parent directory sync.
func (r *DeliveryRoot) CreateExclusiveStream(relPath string, perm os.FileMode, write func(io.Writer) error) error {
	release, guardErr := guardWrite(r.queueBase())
	if guardErr != nil {
		return guardErr
	}
	defer release()
	if err := r.VerifyBase(); err != nil {
		return err
	}
	dir := filepath.Dir(relPath)
	if dir != "." && dir != "" {
		if err := r.root.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	return r.writeStreamAndSync(relPath, perm, write)
}

func (r *DeliveryRoot) writeAndSync(name string, data []byte, perm os.FileMode) (err error) {
	return r.writeStreamAndSync(name, perm, func(w io.Writer) error {
		return writeAll(w, data)
	})
}

func (r *DeliveryRoot) writeStreamAndSync(name string, perm os.FileMode, write func(io.Writer) error) (err error) {
	file, err := r.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
		if err != nil {
			_ = r.root.Remove(name)
		}
	}()
	if err = write(file); err != nil {
		return err
	}
	return file.Sync()
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func (r *DeliveryRoot) cleanupTemp(name string, primary error) error {
	if primary == nil {
		return nil
	}
	if err := r.root.Remove(name); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("%w (cleanup: %v)", primary, err)
	}
	return primary
}

// WriteFileAtomic writes a root-relative file through the pinned capability.
func (r *DeliveryRoot) WriteFileAtomic(dir, filename string, data []byte, perm os.FileMode) (string, error) {
	return r.WriteFileAtomicStream(dir, filename, perm, func(w io.Writer) error {
		return writeAll(w, data)
	})
}

// WriteFileAtomicStream streams a root-relative file through the pinned
// capability, syncing and renaming it atomically only if write succeeds.
func (r *DeliveryRoot) WriteFileAtomicStream(dir, filename string, perm os.FileMode, write func(io.Writer) error) (string, error) {
	release, err := guardStateFile(r.queueBase(), r.Base(), dir, filename)
	if err != nil {
		return "", err
	}
	defer release()
	if err := r.VerifyBase(); err != nil {
		return "", err
	}
	if err := r.root.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return r.replaceInExistingDir(dir, filename, perm, write)
}

func (r *DeliveryRoot) replaceInExistingDir(dir, filename string, perm os.FileMode, write func(io.Writer) error) (string, error) {
	tmpPath, err := atomicTempPath(dir, filename)
	if err != nil {
		return "", err
	}
	finalPath := filepath.Join(dir, filename)
	if err := r.writeStreamAndSync(tmpPath, perm, write); err != nil {
		return "", err
	}
	if err := r.syncDir(dir); err != nil {
		return "", r.cleanupTemp(tmpPath, err)
	}
	if err := r.root.Rename(tmpPath, finalPath); err != nil {
		return "", r.cleanupTemp(tmpPath, err)
	}
	committedPath := r.displayPath(finalPath)
	if err := r.syncDir(dir); err != nil {
		return committedPath, &CommittedDurabilityError{
			FinalPath: committedPath,
			Err:       err,
		}
	}
	return committedPath, nil
}

// writeStateBatchFile stages a file without publishing it. The caller owns
// the batch-wide durability barrier and temporary-file cleanup.
func (r *DeliveryRoot) writeStateBatchFile(dir, filename string, perm os.FileMode, write func(io.Writer) error, flush func(*os.File) error) (tmpName string, err error) {
	name, err := AtomicTempName(filename)
	if err != nil {
		return "", err
	}
	if stateBatchOpenCollisionForTest != nil {
		if err := stateBatchOpenCollisionForTest(name); err != nil {
			return "", err
		}
	}
	tmpPath := filepath.Join(dir, name)
	file, err := r.root.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return "", err
	}
	tmpName = name
	defer func() {
		if closeErr := file.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	if err = write(file); err != nil {
		return tmpName, err
	}
	if err = flush(file); err != nil {
		return tmpName, err
	}
	return tmpName, nil
}

// WriteHeartbeatFile replaces a root-relative heartbeat: a file its writer
// rewrites every few seconds and whose readers treat absent, malformed or
// old content as "not live". The rename keeps every read whole, but nothing
// is fsynced, so a crash may leave the previous beat, an empty file or none.
// A file that records a decision or a commitment uses WriteFileAtomic.
func (r *DeliveryRoot) WriteHeartbeatFile(dir, filename string, data []byte, perm os.FileMode) error {
	release, err := guardStateFile(r.queueBase(), r.Base(), dir, filename)
	if err != nil {
		return err
	}
	defer release()
	if err := r.VerifyBase(); err != nil {
		return err
	}
	if err := r.root.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmpPath, err := atomicTempPath(dir, filename)
	if err != nil {
		return err
	}
	file, err := r.root.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	n, err := file.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = r.root.Rename(tmpPath, filepath.Join(dir, filename))
	}
	return r.cleanupTemp(tmpPath, err)
}

// WriteFileExclusive publishes one immutable root-relative file. It never
// replaces an existing final name; callers that use content-addressed names
// must treat os.ErrExist as a collision or an explicit idempotence decision.
func (r *DeliveryRoot) WriteFileExclusive(dir, filename string, data []byte, perm os.FileMode) (string, error) {
	release, err := guardWrite(r.queueBase())
	if err != nil {
		return "", err
	}
	defer release()
	if err := r.VerifyBase(); err != nil {
		return "", err
	}
	if err := r.root.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	finalPath := filepath.Join(dir, filename)
	if err := r.writeAndSync(finalPath, data, perm); err != nil {
		return "", err
	}
	committedPath := r.displayPath(finalPath)
	if err := r.syncDir(dir); err != nil {
		return committedPath, &CommittedDurabilityError{FinalPath: committedPath, Err: err}
	}
	return committedPath, nil
}

// WriteFileWholeExclusive publishes one immutable root-relative file with
// CreateNewFile's whole-file semantics on the held handle: the bytes go to
// a synced temporary file in dir that is then hard-linked onto the final
// name, which fails when the name exists. A crash can therefore never
// leave an empty or partial file at the final name, where it would block
// every later writer. Both names are root-relative, so the link never
// leaves the held tree, and the directory is synced after the link
// through the handle's sync seam. When the name already exists the error
// wraps os.ErrExist and the existing file is untouched. The caller
// supplies dir that already exists; the write never creates directories.
func (r *DeliveryRoot) WriteFileWholeExclusive(dir, filename string, data []byte, perm os.FileMode) error {
	release, err := guardWrite(r.queueBase())
	if err != nil {
		return err
	}
	defer release()
	if err := r.VerifyBase(); err != nil {
		return err
	}
	tmpPath, err := atomicTempPath(dir, filename)
	if err != nil {
		return err
	}
	file, err := r.root.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if err := writeAllAndSync(file, data); err != nil {
		_ = file.Close()
		_ = r.root.Remove(tmpPath)
		return err
	}
	if err := file.Close(); err != nil {
		_ = r.root.Remove(tmpPath)
		return err
	}
	if err := r.root.Link(tmpPath, filepath.Join(dir, filename)); err != nil {
		_ = r.root.Remove(tmpPath)
		return err
	}
	if err := r.root.Remove(tmpPath); err != nil {
		return err
	}
	return r.syncDir(dir)
}

// ReadFile reads a root-relative file through the pinned capability.
func (r *DeliveryRoot) ReadFile(name string) ([]byte, error) {
	if err := r.VerifyBase(); err != nil {
		return nil, err
	}
	return r.root.ReadFile(name)
}

// ReadDir reads a root-relative directory through the pinned capability.
func (r *DeliveryRoot) ReadDir(name string) ([]os.DirEntry, error) {
	if err := r.VerifyBase(); err != nil {
		return nil, err
	}
	file, err := r.root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	return file.ReadDir(-1)
}

// ScanDirNames visits the entry names of a root-relative directory through
// the pinned capability, in batches. It reads names only: no entry is
// stat'ed or opened, so a large directory costs one listing.
func (r *DeliveryRoot) ScanDirNames(name string, visit func(string) error) error {
	if err := r.VerifyBase(); err != nil {
		return err
	}
	file, err := r.root.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	for {
		names, err := file.Readdirnames(1024)
		for _, entry := range names {
			if err := visit(entry); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// AppendLedgerLine appends one already-serialized line to a durable ledger
// file under dir, creating the file (0600) on first append. The append and
// its fsync are one unit: the record is durable when this returns nil. The
// ledger file is never replaced or truncated — appends only. Callers that
// need per-key serialization must hold their own advisory lock (see
// OpenLockFile) across read-modify-append sequences.
//
// Directory durability: whenever this call is the first durable line of the
// file — because it created the file, because the file existed only as an
// empty crash orphan (created by an earlier O_EXCL open that crashed before
// its write/sync), or because an earlier creation never got its directory
// sync — the whole ancestor directory chain is fsynced before returning, so
// the file NAME is as durable as the record. See ensureLedgerDirDurability.
// On any error the return value is unspecified.
func (r *DeliveryRoot) AppendLedgerLine(dir, filename string, data []byte) (created bool, err error) {
	release, guardErr := guardWrite(r.queueBase())
	if guardErr != nil {
		return false, guardErr
	}
	defer release()
	if r.appendLedgerLineForTest != nil {
		return r.appendLedgerLineForTest(dir, filename, data)
	}
	if err := r.VerifyBase(); err != nil {
		return false, err
	}
	if len(data) == 0 || data[len(data)-1] != '\n' {
		return false, fmt.Errorf("ledger line must end with a newline")
	}
	if err := r.root.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	name := filepath.Join(dir, filename)
	// Creation path first: create exclusively if absent, then write+sync the
	// data. The O_EXCL pre-pass avoids racing the file-existence check with
	// appends.
	_, statErr := r.root.Stat(name)
	switch {
	case errors.Is(statErr, os.ErrNotExist):
		file, createErr := r.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if createErr != nil {
			// Fail closed on a lost creation race (os.ErrExist) too: a bare
			// `break` here would skip the record write and still report a
			// successful append. Callers serialize with the
			// per-transfer lock, so an ErrExist here is unexpected; surface it.
			return false, createErr
		}
		created = true
		if err := writeAllAndSync(file, data); err != nil {
			_ = file.Close()
			return created, err
		}
		if err := file.Close(); err != nil {
			return created, err
		}
	case statErr != nil:
		return false, statErr
	default:
		// Regular append path: file exists (including an empty crash orphan
		// from an earlier O_EXCL create that died before write+sync).
		file, openErr := r.root.OpenFile(name, os.O_WRONLY|os.O_APPEND, 0o600)
		if openErr != nil {
			return false, openErr
		}
		info, infoErr := file.Stat()
		if infoErr != nil {
			_ = file.Close()
			return false, infoErr
		}
		if !info.Mode().IsRegular() {
			_ = file.Close()
			return false, fmt.Errorf("ledger file %s is not a regular file", r.displayPath(name))
		}
		if info.Size() == 0 {
			// The file's on-disk name was never anchored by a synced record;
			// this append is its first durable line.
			created = true
		}
		err = writeAllAndSync(file, data)
		closeErr := file.Close()
		if err != nil {
			return created, err
		}
		if closeErr != nil {
			return created, closeErr
		}
	}
	// Directory durability, unconditionally: after the data sync, sync the
	// containing directory and every ancestor through root-relative dot.
	// This runs on EVERY successful append — created, empty orphan, and
	// existing nonempty files alike — so a name left undurable by an earlier
	// crash or a failed sync is repaired before this call returns. Durable
	// names are never inferred from file existence, size, or created flags.
	if err := r.ensureLedgerDirDurability(dir); err != nil {
		return created, err
	}
	return created, nil
}

// ensureLedgerDirDurability fsyncs the directory holding dir and then every
// ancestor down through root-relative dot, oldest first, so the ledger file's
// NAME is as durable as its synced record. The dot entry is included: a newly
// created subdirectory persists only when its PARENT directory entry is
// synced, so the chain ends at "." (the delivery root itself), not at the
// topmost named ancestor. Existing directories re-sync harmlessly, making
// this also the recovery path for an earlier failed or skipped sync. Call
// after the ledger record's data fsync so the name never outlives the
// content it anchors.
func (r *DeliveryRoot) ensureLedgerDirDurability(dir string) error {
	return r.syncDirChain(dir)
}

// SyncDirChain fsyncs dir and every ancestor through the root, so a
// directory created with its parents survives a power loss along with what
// it holds.
func (r *DeliveryRoot) SyncDirChain(dir string) error {
	if err := r.VerifyBase(); err != nil {
		return err
	}
	return r.syncDirChain(dir)
}

// syncDirChain fsyncs dir itself, then every ancestor down through
// root-relative dot, oldest first (dot last). Existing directories re-sync
// harmlessly (idempotent).
func (r *DeliveryRoot) syncDirChain(dir string) error {
	if err := r.syncDir(dir); err != nil {
		return err
	}
	parts := strings.Split(filepath.ToSlash(filepath.Clean(dir)), "/")
	// Walk from the deepest parent up to dot: "bridge/transfer-ledger/x"
	// syncs "bridge/transfer-ledger", then "bridge", then ".".
	for i := len(parts) - 1; i >= 1; i-- {
		rel := filepath.Join(parts[:i]...)
		if rel == "." || rel == "" {
			rel = "."
		}
		if err := r.syncDir(rel); err != nil {
			return err
		}
	}
	return r.syncDir(".")
}

// Stat stats a root-relative path through the pinned capability.
func (r *DeliveryRoot) Stat(name string) (os.FileInfo, error) {
	if err := r.VerifyBase(); err != nil {
		return nil, err
	}
	return r.root.Stat(name)
}

// Remove removes a root-relative path through the pinned capability.
func (r *DeliveryRoot) Remove(name string) error {
	release, err := guardWrite(r.queueBase())
	if err != nil {
		return err
	}
	defer release()
	if err := r.VerifyBase(); err != nil {
		return err
	}
	return r.root.Remove(name)
}

// OpenLockFile opens or creates a root-relative file for advisory locking.
// The file is opened O_CREATE on its stable name and is never replaced, so
// flock serializes on one inode. Callers must close the returned file.
func (r *DeliveryRoot) OpenLockFile(dir, filename string, perm os.FileMode) (*os.File, error) {
	release, guardErr := guardStateFile(r.queueBase(), r.Base(), dir, filename)
	if guardErr != nil {
		return nil, guardErr
	}
	defer release()
	if err := r.VerifyBase(); err != nil {
		return nil, err
	}
	if err := r.root.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	file, err := r.openExistingDirLock(filepath.Join(dir, filename), perm)
	if errors.Is(err, os.ErrNotExist) {
		if err := r.root.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		return r.openExistingDirLock(filepath.Join(dir, filename), perm)
	}
	return file, err
}

func (r *DeliveryRoot) openExistingDirLock(name string, perm os.FileMode) (*os.File, error) {
	file, err := r.root.OpenFile(name, os.O_CREATE|os.O_RDWR, perm)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, fmt.Errorf("lock file %s is not a regular file", r.displayPath(name))
	}
	return file, nil
}

// SyncDir syncs a root-relative directory through the pinned capability.
func (r *DeliveryRoot) SyncDir(name string) error {
	if err := r.VerifyBase(); err != nil {
		return err
	}
	return r.syncDir(name)
}

// RemoveDLQEnvelopeLock removes the lock file of one DLQ envelope that was just
// purged. Call it only from inside WithDLQEnvelopeLock for that envelope: a
// concurrent opener then locks a fresh file for an envelope that is gone.
func (r *DeliveryRoot) RemoveDLQEnvelopeLock(agent, filename string) error {
	if err := ValidateHandle(agent); err != nil {
		return err
	}
	if err := ValidateMessageFilename(filename); err != nil {
		return err
	}
	err := r.Remove(filepath.Join(MailboxRootRelativePath(agent, MailboxDLQLocks), filename+".lock"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// WithDLQEnvelopeLock runs fn while holding the durable, process-scoped lock
// for one DLQ envelope. The lock file is retained across calls: its advisory
// handle lock is released by the kernel on close or process crash, so no stale
// O_EXCL sentinel can block a later recovery. Only a purge removes it.
func (r *DeliveryRoot) WithDLQEnvelopeLock(agent, filename string, fn func(*DeliveryRoot) error) error {
	release, guardErr := guardWrite(r.queueBase())
	if guardErr != nil {
		return guardErr
	}
	defer release()
	if err := ValidateHandle(agent); err != nil {
		return err
	}
	if err := ValidateMessageFilename(filename); err != nil {
		return err
	}
	if fn == nil {
		return fmt.Errorf("DLQ envelope lock callback is nil")
	}
	return r.WithPinnedBatch(func(batch *DeliveryRoot) error {
		lockDir := MailboxRootRelativePath(agent, MailboxDLQLocks)
		if err := batch.root.MkdirAll(lockDir, 0o700); err != nil {
			return fmt.Errorf("prepare DLQ envelope lock directory: %w", err)
		}
		lockFile, err := batch.root.OpenFile(filepath.Join(lockDir, filename+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return fmt.Errorf("open DLQ envelope lock: %w", err)
		}
		defer func() { _ = lockFile.Close() }()
		return withExclusiveDLQEnvelopeLock(lockFile, func() error {
			// Waiting for the sidecar lock is outside the transaction. Recheck the
			// lexical authorization boundary immediately before the pinned work.
			if err := r.VerifyBase(); err != nil {
				return err
			}
			return fn(batch)
		})
	})
}

// WithConfigLock runs fn while holding an exclusive advisory lock on the
// root's config lock file. The lock file is retained deliberately: its flock
// is released by the kernel on close or process crash, so no stale sentinel
// can block a later registration. This is the mutual-exclusion seam for
// config.json mutations: EnsureAgent uses it to make its read-modify-write
// atomic against concurrent registrations.
func (r *DeliveryRoot) WithConfigLock(fn func(*DeliveryRoot) error) error {
	return r.withConfigLock(WithExclusiveFileLock, fn)
}

// WithConfigLockUntil is WithConfigLock that gives up with lock.ErrStopped,
// without running fn, once stopped reports true.
func (r *DeliveryRoot) WithConfigLockUntil(stopped func() bool, fn func(*DeliveryRoot) error) error {
	return r.withConfigLock(func(file *os.File, locked func() error) error {
		return lock.WithExclusiveFileLockUntilFile(file, stopped, locked)
	}, fn)
}

func (r *DeliveryRoot) withConfigLock(hold func(*os.File, func() error) error, fn func(*DeliveryRoot) error) error {
	if fn == nil {
		return fmt.Errorf("config lock callback is nil")
	}
	lockFile, err := r.OpenLockFile("meta", "config.lock", 0o600)
	if err != nil {
		return fmt.Errorf("open config lock: %w", err)
	}
	defer func() { _ = lockFile.Close() }()
	return hold(lockFile, func() error {
		if err := r.VerifyBase(); err != nil {
			return err
		}
		return fn(r)
	})
}

// ReadRegularNoFollow reads a root-relative regular file while refusing an
// initially symlinked artifact and detecting replacement between lstat/open.
func (r *DeliveryRoot) ReadRegularNoFollow(name string) ([]byte, error) {
	if r.readRegularNoFollowForTest != nil {
		return r.readRegularNoFollowForTest(name)
	}
	file, _, err := r.OpenRegularNoFollow(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	return io.ReadAll(file)
}

// OpenRegularNoFollow opens a root-relative regular file through the pinned
// capability while refusing symlinks and detecting replacement during open.
// The caller must close the returned file.
func (r *DeliveryRoot) OpenRegularNoFollow(name string) (*os.File, os.FileInfo, error) {
	if err := r.VerifyBase(); err != nil {
		return nil, nil, err
	}
	before, err := r.root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if err := validateRegularNoFollowFile(r.displayPath(name), before); err != nil {
		return nil, nil, err
	}
	file, err := openRegularNoFollowRoot(r.root, name)
	if err != nil {
		return nil, nil, err
	}
	after, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	if err := validateRegularNoFollowFile(r.displayPath(name), after); err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	if !os.SameFile(before, after) {
		_ = file.Close()
		return nil, nil, fmt.Errorf("queue artifact changed while opening: %s", r.displayPath(name))
	}
	return file, after, nil
}

// SyncRegularNoFollow fsyncs the contents of the root-relative regular file
// name, opened without following a symlink.
func (r *DeliveryRoot) SyncRegularNoFollow(name string) error {
	file, _, err := r.OpenRegularNoFollow(name)
	if err != nil {
		return err
	}
	syncErr := syncFile(file)
	closeErr := file.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// fullFlushStateBatchFile is the fallback when a filesystem cannot flush the
// batch directory. It restores the per-file durability guarantee before any
// staged file is published.
func (r *DeliveryRoot) fullFlushStateBatchFile(path string) (err error) {
	file, err := r.root.Open(path)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	return syncFile(file)
}
