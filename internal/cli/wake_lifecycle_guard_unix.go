//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
	"github.com/avivsinai/agent-message-queue/internal/zapfence"
	"golang.org/x/sys/unix"
)

const wakeLifecycleGuardFileName = ".wake.lifecycle.lock"

// errWakeStopOutcomeIndeterminate marks a deadline/cancellation after a wake
// stop request or signal was already dispatched, so the wake may still be
// stopping or may already have exited.
var errWakeStopOutcomeIndeterminate = errors.New("wake stop dispatched; outcome indeterminate before deadline")

type wakeAgentDir struct {
	path   string
	file   *os.File
	mu     sync.RWMutex
	closed bool
}

// Raw wake writes hold registration protection through the last directory sync.
func guardWakeWrite(root string) (func(), error) {
	h, err := admitZapGate(root)
	if err != nil {
		return nil, err
	}
	release, err := zapfence.Guard(root)
	if err != nil {
		h.Release()
		return nil, err
	}
	return func() { release(); h.Release() }, nil
}

func (d *wakeAgentDir) guardWrite() (func(), error) {
	return guardWakeWrite(filepath.Dir(filepath.Dir(d.path)))
}

func openWakeAgentDir(root, me string) (*wakeAgentDir, error) {
	if err := fsq.ValidateHandle(me); err != nil {
		return nil, err
	}
	path := fsq.AgentBase(root, me)
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		release, err := guardWakeWrite(root)
		if err != nil {
			return nil, err
		}
		defer release()
		if err := os.MkdirAll(path, 0o700); err != nil {
			return nil, fmt.Errorf("create wake agent directory %s: %w", path, err)
		}
	}
	return openWakeDirectory(path, "wake agent directory")
}

// openExistingWakeAgentDir opens agents/<me> without creating it, so a typo
// handle is a not-found error and not a new mailbox directory.
func openExistingWakeAgentDir(root, me string) (*wakeAgentDir, error) {
	if err := fsq.ValidateHandle(me); err != nil {
		return nil, UsageError("--me: %v", err)
	}
	path := fsq.AgentBase(root, me)
	if _, err := os.Lstat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, NotFoundError(
				"mailbox for %q not found at %s; check the handle or run amq init",
				me, path,
			)
		}
		return nil, fmt.Errorf("stat wake agent directory %s: %w", path, err)
	}
	return openWakeDirectory(path, "wake agent directory")
}

func openWakeDirectory(path, label string) (*wakeAgentDir, error) {
	file, err := ownedfile.OpenDirectory(path, label)
	if err != nil {
		return nil, err
	}
	return &wakeAgentDir{path: path, file: file}, nil
}

func validateWakeAgentDir(path string, info os.FileInfo) error {
	return ownedfile.ValidateDirectory("wake agent directory", path, info)
}

func (d *wakeAgentDir) withFD(fn func(int) error) error {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return fmt.Errorf("wake agent directory %s is closed", d.path)
	}
	return fn(int(d.file.Fd()))
}

func (d *wakeAgentDir) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	return d.file.Close()
}

// Lock order: lifecycle guard -> wake lock/target/ready reads and mutations.
// Release the lifecycle guard before any child wait, pidfd exit wait, or
// control wait. Child/cooperative wake paths reacquire it for exact-generation
// cleanup and final readiness publication. Never wait on a child while holding
// the lifecycle guard.

// wakeGuardOptions selects how the lifecycle guard is acquired.
type wakeGuardOptions struct {
	// existing opens only an existing guard file and never creates one.
	existing bool
	// noWait takes the lock with LOCK_NB and polls a held guard until
	// retryTimeout elapses; a zero retryTimeout makes exactly one attempt.
	// Without noWait, acquisition blocks and retryTimeout is unused.
	noWait       bool
	retryTimeout time.Duration
}

var (
	// wakeGuardWait creates the guard file if needed and blocks until held.
	wakeGuardWait = wakeGuardOptions{}
	// wakeGuardNoWait creates the guard file if needed and refuses a guard
	// still held after wakeLifecycleGuardRetryTimeout.
	wakeGuardNoWait = wakeGuardOptions{
		noWait:       true,
		retryTimeout: wakeLifecycleGuardRetryTimeout,
	}
	// wakeGuardExisting requires an existing guard file and blocks until held.
	wakeGuardExisting = wakeGuardOptions{existing: true}
	// wakeGuardExistingNoWait requires an existing guard file and refuses a
	// guard still held after wakeLifecycleGuardRetryTimeout.
	wakeGuardExistingNoWait = wakeGuardOptions{
		existing:     true,
		noWait:       true,
		retryTimeout: wakeLifecycleGuardRetryTimeout,
	}
)

func wakeContextTimeout(ctx context.Context, fallback time.Duration) (time.Duration, error) {
	if ctx == nil {
		return fallback, nil
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return fallback, nil
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return 0, context.DeadlineExceeded
	}
	if fallback > 0 && remaining > fallback {
		return fallback, nil
	}
	return remaining, nil
}

func wakeGuardOptionsForContext(ctx context.Context, opts wakeGuardOptions) (wakeGuardOptions, error) {
	if ctx == nil {
		return opts, nil
	}
	if err := ctx.Err(); err != nil {
		return opts, err
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return opts, nil
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return opts, context.DeadlineExceeded
	}
	opts.noWait = true
	if opts.retryTimeout == 0 || remaining < opts.retryTimeout {
		opts.retryTimeout = remaining
	}
	return opts, nil
}

// withWakeLifecycleGuardInDir runs fn under the lifecycle guard and releases
// the guard when fn returns.
func withWakeLifecycleGuardInDir(
	agentDir *wakeAgentDir,
	opts wakeGuardOptions,
	fn func(int) error,
) error {
	return withWakeLifecycleGuardLeaseInDir(
		agentDir,
		opts,
		func(dirfd int, lease *wakeLifecycleGuardLease) (retErr error) {
			defer func() { retErr = errors.Join(retErr, lease.release()) }()
			return fn(dirfd)
		},
	)
}

type wakeLifecycleGuardLease struct {
	file     *os.File
	path     string
	locked   bool
	released bool
}

func (lease *wakeLifecycleGuardLease) release() error {
	if lease == nil || lease.released {
		return nil
	}
	lease.released = true
	if lease.file == nil {
		return nil
	}
	var unlockErr error
	if lease.locked {
		unlockErr = lock.Unlock(lease.file)
	}
	closeErr := lease.file.Close()
	return errors.Join(unlockErr, closeErr)
}

// withWakeLifecycleGuardLeaseInDir acquires the lifecycle guard and passes
// its lease to fn, which owns the release.
func withWakeLifecycleGuardLeaseInDir(
	agentDir *wakeAgentDir,
	opts wakeGuardOptions,
	fn func(int, *wakeLifecycleGuardLease) error,
) error {
	return agentDir.withFD(func(dirfd int) error {
		path := filepath.Join(agentDir.path, wakeLifecycleGuardFileName)
		lease, err := openAndAcquireWakeLifecycleGuardLeaseAt(
			dirfd,
			path,
			agentDir,
			opts.existing,
			opts.noWait,
			opts.retryTimeout,
		)
		if err != nil {
			return err
		}
		return fn(dirfd, lease)
	})
}

func openAndAcquireWakeLifecycleGuardLeaseAt(
	dirfd int,
	path string,
	agentDir *wakeAgentDir,
	existing bool,
	noWait bool,
	retryTimeout time.Duration,
) (*wakeLifecycleGuardLease, error) {
	var (
		file *os.File
		err  error
	)
	if existing {
		file, err = openExistingWakeLifecycleGuardAt(dirfd, path)
	} else {
		file, err = openWakeLifecycleGuardAt(dirfd, path)
	}
	if err != nil {
		return nil, err
	}
	lease := &wakeLifecycleGuardLease{file: file, path: path}
	if err := acquireWakeLifecycleGuard(file, path, agentDir, noWait, retryTimeout); err != nil {
		_ = file.Close()
		return nil, err
	}
	lease.locked = true

	info, err := file.Stat()
	if err != nil {
		_ = lease.release()
		return nil, fmt.Errorf("stat wake lifecycle guard %s: %w", path, err)
	}
	if err := validateWakeLifecycleGuard(path, info); err != nil {
		_ = lease.release()
		return nil, err
	}
	var pathFile *os.File
	if existing {
		pathFile, err = openExistingWakeLifecycleGuardAt(dirfd, path)
	} else {
		pathFile, err = openWakeLifecycleGuardAt(dirfd, path)
	}
	if err != nil {
		_ = lease.release()
		return nil, fmt.Errorf("re-open wake lifecycle guard after acquisition: %w", err)
	}
	pathInfo, statErr := pathFile.Stat()
	_ = pathFile.Close()
	if statErr != nil {
		_ = lease.release()
		return nil, fmt.Errorf("stat wake lifecycle guard path %s: %w", path, statErr)
	}
	if !sameWakeFileIdentity(info, pathInfo) {
		_ = lease.release()
		return nil, fmt.Errorf("wake lifecycle guard %s changed while acquiring", path)
	}
	return lease, nil
}

func openWakeLifecycleGuardAt(dirfd int, path string) (*os.File, error) {
	flags := unix.O_RDWR | unix.O_NONBLOCK | unix.O_NOFOLLOW | unix.O_CLOEXEC
	var fd int
	var err error
	for attempt := 0; attempt < 100; attempt++ {
		fd, err = unix.Openat(dirfd, wakeLifecycleGuardFileName, flags, 0)
		if err == nil {
			break
		}
		if err != unix.ENOENT {
			return nil, fmt.Errorf("open wake lifecycle guard %s: %w", path, err)
		}
		fd, err = unix.Openat(dirfd, wakeLifecycleGuardFileName, flags|unix.O_CREAT|unix.O_EXCL, 0o600)
		if err == nil {
			break
		}
		if err != unix.EEXIST {
			return nil, fmt.Errorf("create wake lifecycle guard %s: %w", path, err)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("open wake lifecycle guard %s after concurrent creation: %w", path, err)
	}
	file := os.NewFile(uintptr(fd), path)
	info, statErr := file.Stat()
	if statErr != nil {
		_ = file.Close()
		return nil, fmt.Errorf("stat wake lifecycle guard %s: %w", path, statErr)
	}
	if validateErr := validateWakeLifecycleGuard(path, info); validateErr != nil {
		_ = file.Close()
		return nil, validateErr
	}
	return file, nil
}

func openExistingWakeLifecycleGuardAt(dirfd int, path string) (*os.File, error) {
	flags := unix.O_RDWR | unix.O_NONBLOCK | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Openat(dirfd, wakeLifecycleGuardFileName, flags, 0)
	if err != nil {
		return nil, fmt.Errorf("open existing wake lifecycle guard %s: %w", path, err)
	}
	file := os.NewFile(uintptr(fd), path)
	info, statErr := file.Stat()
	if statErr != nil {
		_ = file.Close()
		return nil, fmt.Errorf("stat wake lifecycle guard %s: %w", path, statErr)
	}
	if validateErr := validateWakeLifecycleGuard(path, info); validateErr != nil {
		_ = file.Close()
		return nil, validateErr
	}
	return file, nil
}

const (
	wakeLifecycleGuardRetryInterval = 10 * time.Millisecond
	wakeLifecycleGuardRetryTimeout  = 500 * time.Millisecond
)

func acquireWakeLifecycleGuard(
	file *os.File,
	path string,
	agentDir *wakeAgentDir,
	noWait bool,
	retryTimeout time.Duration,
) error {
	if !noWait {
		if err := lock.Lock(file); err != nil {
			return fmt.Errorf("acquire wake lifecycle guard %s: %w", path, err)
		}
		return nil
	}
	deadline := time.Now().Add(retryTimeout)
	for {
		ok, err := lock.TryLock(file)
		if err != nil {
			return fmt.Errorf("acquire wake lifecycle guard %s: %w", path, err)
		}
		if ok {
			return nil
		}
		if !time.Now().Before(deadline) {
			root := filepath.Dir(filepath.Dir(agentDir.path))
			agent := filepath.Base(agentDir.path)
			remedy := wakeCheckRemedy(root, agent).String()
			return fmt.Errorf(
				"wake lifecycle guard %s is held by another process; holder is unknown after %s; inspect with %s or escalate manually",
				path,
				retryTimeout,
				remedy,
			)
		}
		time.Sleep(wakeLifecycleGuardRetryInterval)
	}
}

func wakeLifecycleGuardMissingAt(agentDir *wakeAgentDir) (bool, error) {
	missing := false
	err := agentDir.withFD(func(dirfd int) error {
		var info unix.Stat_t
		err := unix.Fstatat(
			dirfd,
			wakeLifecycleGuardFileName,
			&info,
			unix.AT_SYMLINK_NOFOLLOW,
		)
		if err == unix.ENOENT {
			missing = true
			return nil
		}
		return err
	})
	return missing, err
}

func validateWakeLifecycleGuard(path string, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return fmt.Errorf("wake lifecycle guard %s must be a regular file", path)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		return fmt.Errorf("wake lifecycle guard %s mode is %o, want 0600", path, got)
	}
	return validateWakeTargetPathOwnership("wake lifecycle guard", path, info)
}
