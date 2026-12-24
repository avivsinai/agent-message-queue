package zapprocess

import (
	"net"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/avivsinai/agent-message-queue/internal/remote/manifest"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Darwin reports flock owners as PID -1. The verified serve image opens
// its endpoint only inside the lifetime of the shared writer lease. Bind
// that listener to the child in the kernel, without sending a request.
func holdsWriterLease(pid int, root string) bool {
	base, err := zapgate.FamilyBase(root)
	if err != nil {
		return false
	}
	path := filepath.Join(base, "meta", zapgate.WritersLockName)
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	socket := manifest.EndpointSocketPath(filepath.Join(root, "extensions", "remote"))
	conn, err := net.DialTimeout("unix", socket, time.Second)
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()
	raw, err := conn.(*net.UnixConn).SyscallConn()
	if err != nil {
		return false
	}
	var peer int
	var peerErr error
	if err := raw.Control(func(fd uintptr) { peer, peerErr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID) }); err != nil || peerErr != nil || peer != pid {
		return false
	}
	lk := unix.Flock_t{Type: unix.F_WRLCK}
	if unix.FcntlFlock(f.Fd(), unix.F_GETLK, &lk) != nil || lk.Type != unix.F_RDLCK || lk.Pid != -1 {
		return false
	}
	current, err := os.Lstat(path)
	return err == nil && os.SameFile(info, current)
}

func matchesRemote(pid int, want selfupgrade.ImageEvidence) bool {
	mapped, err := selfupgrade.InspectDarwinMappedImage(pid, selfupgrade.ProcessExecutablePath)
	if err != nil || filepath.Base(mapped.Path) != "amq-remote" {
		return false
	}
	image, err := selfupgrade.CaptureImageEvidence(mapped.Path, want.EmbeddedVersion)
	return err == nil && image.SHA256 == want.SHA256 && mapped.Identity.Device == image.Device &&
		mapped.Identity.Inode == image.Inode && mapped.Size == image.Size
}
