//go:build darwin || linux

package linkipc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

// linkDir holds the sockets and the settings of the link in the AMQ home.
const linkDir = "link"

// ErrNoListener reports that nothing listens on a local link socket.
var ErrNoListener = errors.New("nothing listens on the local link socket")

// Dir is the private link directory of this user. It may not exist.
func Dir() (string, error) {
	home, err := amqhome.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, linkDir), nil
}

// ReadPrivate reads one file of the link directory. The file and the directory
// must belong to this user and be private. A missing file is nil.
func ReadPrivate(name string, limit int) ([]byte, error) {
	dir, err := linkPath()
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return ReadOwned(dir, name, limit, 0o600)
}

// ReadOwned reads one file of a private directory of this user, as ReadPrivate
// does. A zero mode accepts any file that only this user can write.
func ReadOwned(dir, name string, limit int, mode os.FileMode) ([]byte, error) {
	if err := checkDir(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	for attempt := 1; ; attempt++ {
		data, exists, err := ownedfile.ReadSetting(dir, name, "link file", limit, mode)
		// A file that is replaced during the read is read again.
		if _, moved := errors.AsType[*ownedfile.SnapshotReadChangedError](err); moved && attempt < 5 {
			continue
		}
		if err != nil || !exists {
			return nil, err
		}
		return data, nil
	}
}

// checkDir refuses a directory that is not a private one of this user.
func checkDir(dir string) error {
	f, err := ownedfile.OpenDirectory(dir, "link directory")
	if err != nil {
		return err
	}
	info, err := f.Stat()
	_ = f.Close()
	if err != nil {
		return err
	}
	if info.Mode().Perm() != 0o700 {
		return fmt.Errorf("link directory %s has mode %o; run chmod 700 on it", dir, info.Mode().Perm())
	}
	return nil
}

// linkPath checks that the AMQ home and the link directory are this user's.
func linkPath() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	home, err := ownedfile.OpenDirectory(filepath.Dir(dir), "AMQ home directory")
	if err != nil {
		return "", err
	}
	_ = home.Close()
	return dir, checkDir(dir)
}

// socketPath checks the directory and the length that the platform can bind.
func socketPath(name string, create bool) (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	if create {
		if _, err := amqhome.EnsureDir(); err != nil {
			return "", err
		}
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	if _, err := linkPath(); err != nil {
		return "", err
	}
	return socketFile(dir, name)
}

// CheckServicePaths checks the fixed-length socket names before setup
// creates the queue or any keys. The directory need not exist yet.
func CheckServicePaths() error {
	dir, err := Dir()
	if err != nil {
		return err
	}
	for _, service := range Services() {
		// The queue identity changes only the value of the fixed-size tag.
		name, err := serviceSocket(service, "pending")
		if err != nil {
			return err
		}
		if _, err := socketFile(dir, name); err != nil {
			return err
		}
	}
	return nil
}

func socketFile(dir, name string) (string, error) {
	path := filepath.Join(dir, name)
	if limit := len(unix.RawSockaddrUnix{}.Path); len(path) >= limit {
		return "", fmt.Errorf("link socket path %s has %d bytes; the system allows %d", path, len(path), limit-1)
	}
	return path, nil
}

// checkSocket refuses anything at path but a private socket of this user.
func checkSocket(path string) (os.FileInfo, error) {
	info, err := ownSocket(path)
	if err == nil && info.Mode().Perm() != 0o600 {
		err = fmt.Errorf("%s is not a private socket (%s)", path, info.Mode())
	}
	return info, err
}

// ownSocket refuses anything at path but a socket of this user.
func ownSocket(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode().Type() != os.ModeSocket {
		return nil, fmt.Errorf("%s is not a socket (%s)", path, info.Mode())
	}
	return info, ownedfile.ValidatePathOwnership("link socket", path, info)
}

func dialSocket(ctx context.Context, name string) (net.Conn, error) {
	path, err := socketPath(name, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrNoListener, name)
	}
	if err != nil {
		return nil, err
	}
	before, err := checkSocket(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrNoListener, name)
	}
	if err != nil {
		return nil, err
	}
	conn, err := new(net.Dialer).DialContext(ctx, "unix", path)
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrNoListener, name)
	}
	if err != nil {
		return nil, err
	}
	after, err := checkSocket(path)
	if err == nil && !os.SameFile(before, after) {
		err = fmt.Errorf("%s changed while connecting", path)
	}
	if err == nil {
		err = checkPeer(conn)
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// checkPeer refuses a peer process of another effective user.
func checkPeer(conn net.Conn) error {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("link peer is not on a unix socket")
	}
	raw, err := unixConn.SyscallConn()
	if err != nil {
		return err
	}
	var uid int
	var credErr error
	if err := raw.Control(func(fd uintptr) { uid, credErr = peerUID(int(fd)) }); err != nil {
		return err
	}
	if credErr != nil {
		return fmt.Errorf("read link peer credentials: %w", credErr)
	}
	if uid != os.Geteuid() {
		return fmt.Errorf("link peer runs as uid %d, want %d", uid, os.Geteuid())
	}
	return nil
}

// Listener is one local link socket that this process owns.
type Listener struct {
	listener *net.UnixListener
	path     string
	info     os.FileInfo
	owner    *os.File
	guard    *os.File
	closing  sync.Once
	err      error
}

// listen takes the socket for the life of the process. The lock beside it
// decides ownership, so a socket without a lock holder is a leftover, and one
// that still answers is refused all the same.
func listen(name string) (_ *Listener, err error) {
	path, err := socketPath(name, true)
	if err != nil {
		return nil, err
	}
	suffix := ".lock"
	var guard *os.File
	if name == companionSocket {
		guard, err = tryCompanionGuard(path)
		if err != nil {
			return nil, err
		}
		if guard == nil {
			return nil, fmt.Errorf("%s already has a listener: %w", path, syscall.EADDRINUSE)
		}
		defer func() {
			if err != nil {
				_ = guard.Close()
			}
		}()
		suffix = companionOwner
	}
	owner, err := os.OpenFile(path+suffix, os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open link socket lock: %w", err)
	}
	defer func() {
		if err != nil {
			_ = owner.Close()
		}
	}()
	held, err := lock.TryLock(owner)
	if err != nil {
		return nil, fmt.Errorf("lock link socket: %w", err)
	}
	if !held {
		return nil, fmt.Errorf("%s already has a listener: %w", path, syscall.EADDRINUSE)
	}
	switch _, err := ownSocket(path); {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("refusing to replace: %w", err)
	default:
		// A process that ended before it set the mode left the umask's.
		if err := os.Chmod(path, 0o600); err != nil {
			return nil, err
		}
		probe, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			_ = probe.Close()
			return nil, fmt.Errorf("%s already has a listener: %w", path, syscall.EADDRINUSE)
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("cannot tell whether %s is in use: %w", path, err)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	listener.SetUnlinkOnClose(false)
	defer func() {
		if err != nil {
			_ = listener.Close()
		}
	}()
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}
	info, err := checkSocket(path)
	if err != nil {
		return nil, err
	}
	return &Listener{listener: listener, path: path, info: info, owner: owner, guard: guard}, nil
}

// Accept returns the next caller that runs as the same user. It closes any
// other caller before it reads or writes a byte.
func (l *Listener) Accept() (*Pending, error) {
	for {
		conn, err := l.listener.Accept()
		if err != nil {
			return nil, err
		}
		if checkPeer(conn) != nil {
			_ = conn.Close()
			continue
		}
		return &Pending{conn: conn}, nil
	}
}

// Close stops listening and removes the socket if it is still this one.
func (l *Listener) Close() error {
	l.closing.Do(func() {
		l.err = l.listener.Close()
		if now, err := os.Lstat(l.path); err == nil && os.SameFile(l.info, now) {
			l.err = errors.Join(l.err, os.Remove(l.path))
		}
		l.err = errors.Join(l.err, l.owner.Close())
		if l.guard != nil {
			l.err = errors.Join(l.err, l.guard.Close())
		}
	})
	return l.err
}
