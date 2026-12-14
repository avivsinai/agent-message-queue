package zapprocess

import (
	"os"
	"path/filepath"
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

type remoteScan struct {
	root   string
	verify func(up, serve process) bool
}

// The process listing only selects candidates. Neither command text nor a
// lease held by a different process can establish a pair.
func (s remoteScan) leasedPairs(processes []process) map[int]bool {
	resolved := make(map[int]bool)
	if s.verify == nil {
		return resolved
	}
	var parents, children []process
	for _, p := range processes {
		if !p.startKnown || executableName(p.executable) != "amq-remote" || len(p.args) == 0 {
			continue
		}
		switch p.args[0] {
		case "up":
			parents = append(parents, p)
		case "serve":
			children = append(children, p)
		}
	}
	for _, up := range parents {
		for _, serve := range children {
			if s.verify(up, serve) {
				resolved[up.pid], resolved[serve.pid] = true, true
				break
			}
		}
	}
	return resolved
}

// Restrict resolution to the login service and its default supervised child.
// A self-upgrade may change the mapped path without changing the PID.
func verifiedRemotePair(up, serve process) bool {
	parent, ok := scanHolder(up)
	if !ok {
		return false
	}
	child, ok := scanHolder(serve)
	if !ok || !launch.DirectChild(parent, child) {
		return false
	}
	args, err := launch.ProcessArgs(up.pid)
	if err != nil || len(args) != 4 || args[1] != "up" || args[2] != "--root" || !filepath.IsAbs(args[3]) {
		return false
	}
	root := args[3]
	args, err = launch.ProcessArgs(serve.pid)
	if err != nil || len(args) != 6 || !slices.Equal(args[1:], []string{"serve", "--root", root, "--me", "remote"}) {
		return false
	}
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return false
	}
	installed, err := selfupgrade.CaptureImageEvidenceWithEmbeddedVersion(filepath.Join(filepath.Dir(exe), "amq-remote"))
	if err != nil {
		return false
	}
	return matchesRemote(up.pid, installed) && matchesRemote(serve.pid, installed) &&
		holdsWriterLease(serve.pid, root) && launch.DirectChild(parent, child) &&
		matchesRemote(up.pid, installed) && matchesRemote(serve.pid, installed)
}

func scanHolder(p process) (launch.HolderIdentity, bool) {
	h, err := launch.HolderOf(p.pid)
	if err != nil {
		return h, false
	}
	start, err := launch.ProcessStartUnix(h)
	return h, err == nil && start == p.started.Unix()
}
