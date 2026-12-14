//go:build linux

package zapprocess

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// holdsWriterLease requires a granted shared flock for this PID on the
// family's current writer lock. A blocked request has an extra "->" field.
func holdsWriterLease(pid int, root string) bool {
	if pid <= 0 {
		return false
	}
	base, err := zapgate.FamilyBase(root)
	if err != nil {
		return false
	}
	path := filepath.Join(base, "meta", zapgate.WritersLockName)
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
		return false
	}
	wantFile := fmt.Sprintf("%02x:%02x:%d", unix.Major(st.Dev), unix.Minor(st.Dev), st.Ino)
	wantPID := strconv.Itoa(pid)
	f, err := os.Open("/proc/locks")
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 8 && fields[1] == "FLOCK" && fields[2] == "ADVISORY" &&
			fields[3] == "READ" && fields[4] == wantPID && fields[5] == wantFile &&
			fields[6] == "0" && fields[7] == "EOF" {
			var current unix.Stat_t
			return unix.Lstat(path, &current) == nil && current.Dev == st.Dev && current.Ino == st.Ino
		}
	}
	return false
}

func matchesRemote(pid int, want selfupgrade.ImageEvidence) bool {
	path, err := launch.ProcessExecutable(pid)
	if err != nil || filepath.Base(path) != "amq-remote" {
		return false
	}
	// Hash the running inode even if the installed path was replaced.
	file, err := os.Open(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	got, err := selfupgrade.CaptureImageEvidenceFromOpenFile(file, path, want.EmbeddedVersion, selfupgrade.ImageMethodPathnameObserved)
	return err == nil && got.SHA256 == want.SHA256
}
