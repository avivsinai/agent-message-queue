package launch

import (
	"fmt"
	"net"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// The kernel identifies the process at the far end, including when the
// public socket path has been replaced since the layout was created.
func cmuxSocketGeneration(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return "", fmt.Errorf("cmux endpoint is not a Unix socket")
	}
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	raw, err := conn.(*net.UnixConn).SyscallConn()
	if err != nil {
		return "", err
	}
	var pid int
	var peerErr error
	if err := raw.Control(func(fd uintptr) { pid, peerErr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID) }); err != nil {
		return "", err
	}
	if peerErr != nil {
		return "", peerErr
	}
	holder, err := HolderOf(pid)
	if err != nil {
		return "", err
	}
	if holder.BootID == "" {
		return "", fmt.Errorf("cmux server boot identity is unavailable")
	}
	return fmt.Sprintf("%d:%s:%s", pid, holder.ProcessStart, holder.BootID), nil
}
