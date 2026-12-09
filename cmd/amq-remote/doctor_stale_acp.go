package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

// execIdentity is one executable's filesystem identity: its device and
// inode. Two processes run the same binary exactly when dev and inode
// match; a touch, a chmod, or a symlink retarget cannot forge that pair.
type execIdentity struct {
	Dev   uint64
	Inode uint64
	// Path is the executable's name as the system reports it for a running
	// process; "" when it is not known. It is not part of the identity.
	Path string
}

// lsofMissing retains the absent-tool cause behind the stored probe
// reason. Empty output and timeouts remain different unknown identities.
type lsofMissing struct{ err error }

func (e lsofMissing) Error() string { return "lsof is not available: " + e.err.Error() }
func (e lsofMissing) Unwrap() error { return e.err }

func newLsofMissing(err error) error {
	if !errors.Is(err, exec.ErrNotFound) {
		return nil
	}
	return lsofMissing{err: err}
}

// acpProcess is one running amq-acp candidate with its launch name.
type acpProcess struct {
	PID  int
	Name string
}

// staleProbe is the outcome of checking one candidate process: it is
// stale when it runs a different executable, or unknown when its identity
// could not be read. Unknown is not current: it never counts as fine and
// is reported, never guessed.
type staleProbe struct {
	PID   int
	Stale bool
	// Deleted is a stale process whose executable no longer exists: an
	// upgrade removed it, so the process runs a version no file holds.
	Deleted bool
	Reason  string // set when the identity could not be read
}

// staleInspection is what one pass of the stale harness check collected,
// including what it could NOT collect. A failed step is recorded as an
// error and the pass is never empty: advice must survive a failed ps or
// an unresolvable installed path.
type staleInspection struct {
	Probes   []staleProbe
	Path     string // the resolved installed amq-acp, when it resolved
	ListErr  error  // the process-list collection failed
	PathErr  error  // the installed amq-acp path could not be resolved
	IdentErr error  // the installed amq-acp identity could not be read
}

// staleACPSupported reports whether this platform can run the stale
// harness inspection at all: process listing and process identity exist
// only on Linux and the BSDs (macOS included). An unsupported platform is
// quiet on purpose — not a failed inspection — so the caller skips the
// WHOLE pass before any lookup.
var staleACPSupported = staleACPSupportedOS

// probeTimeout is the ONE total deadline for the whole stale probe, ps
// included. Tests shorten it.
var probeTimeout = 3 * time.Second

// childWaitDelay bounds how long Output may wait to close the pipes after
// a child's deadline, so a stalled child holding the pipe cannot block it.
const childWaitDelay = 500 * time.Millisecond

// listACPProcesses lists running amq-acp candidates by comm basename.
// Tests replace this seam. Nothing is listed on Windows.
var listACPProcesses = listACPProcessesOS

// processIdentity reads the executable identity of one running process.
// Tests replace this seam. An error means unknown, not current.
var processIdentity = processIdentityOS

// installedACPPath resolves the amq-acp that the installed amq-remote ships
// with: amq-remote's own real path (symlinks resolved), with amq-acp beside
// it.
var installedACPPath = installedACPPathFn

func installedACPPathFn() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(self)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(real), "amq-acp"), nil
}

// storedCopyOf reports whether a running image is the version-store copy of
// the installed amq-acp.
var storedCopyOf = selfupgrade.StoredCopyOf

// installedIdentity is the (dev, inode) of the resolved installed amq-acp.
var installedIdentity = installedIdentityOS

func idSame(a, b execIdentity) bool {
	return a.Dev == b.Dev && a.Inode == b.Inode
}

// staleACPInspect runs one full inspection pass under one total deadline,
// ps included: a single context bounds the whole pass, and every exec uses
// exec.CommandContext with WaitDelay, so a stalled child cannot extend it.
// A process whose identity cannot be read is unknown, not current. A
// failed step is recorded on the inspection, never swallowed: the caller
// reports it as advice, and partial results (complete candidate rows
// already parsed from a timed-out ps) are still checked.
func staleACPInspect(ctx context.Context) staleInspection {
	var insp staleInspection
	if !staleACPSupported {
		return insp // quiet by design on unsupported platforms
	}
	insp.Path, insp.PathErr = installedACPPath()
	procs, listErr := listACPProcesses(ctx)
	insp.ListErr = listErr
	installed, identErr := installedIdentity()
	insp.IdentErr = identErr
	for _, p := range procs {
		probe := staleProbe{PID: p.PID}
		switch {
		case insp.IdentErr != nil:
			probe.Reason = "the installed amq-acp could not be resolved"
		default:
			id, err := processIdentity(ctx, p.PID)
			stale := err == nil && !idSame(id, installed)
			if stale {
				// A process that runs from the version store runs a copy:
				// it is current when the copy holds the installed content.
				var stored bool
				stored, err = storedCopyOf(id.Path, insp.Path)
				stale = !stored
			}
			switch {
			case err != nil:
				probe.Reason = err.Error()
			case stale:
				probe.Stale, probe.Deleted = true, imageDeleted(id.Path)
			}
		}
		insp.Probes = append(insp.Probes, probe)
	}
	return insp
}

// imageDeleted reports whether a running process's executable, named path,
// is gone: Linux marks it " (deleted)", and elsewhere the name no longer
// exists. An unknown name is not evidence.
func imageDeleted(path string) bool {
	if path == "" {
		return false
	}
	if strings.HasSuffix(path, " (deleted)") {
		return true
	}
	_, err := os.Stat(path)
	return errors.Is(err, os.ErrNotExist)
}

// staleACPNotes turns probe outcomes into advice notes: one per stale
// process (naming it and the installed path, with the restart remedy) and, when anything is unknown, one note per distinct reason
// naming every affected pid. Stale is advice, not a failure: a different
// identity can also be a byte-identical copy or another binary with the
// same name, so the operator decides.
func staleACPNotes(probes []staleProbe, path string) []boundaryFailure {
	var notes []boundaryFailure
	reasonPids := map[string][]int{}
	for _, p := range probes {
		switch {
		case p.Deleted:
			// staleACPFailures reports it.
		case p.Stale:
			notes = append(notes, boundaryFailure{
				Boundary: "stale_harness",
				Subject:  fmt.Sprintf("pid %d", p.PID),
				Detail:   fmt.Sprintf("amq-acp pid %d runs a different executable than the installed %s", p.PID, path),
				Remedy:   "Restart that amq-acp process so it runs the installed amq-acp",
			})
		case p.Reason != "":
			reasonPids[p.Reason] = append(reasonPids[p.Reason], p.PID)
		}
	}
	reasons := make([]string, 0, len(reasonPids))
	for reason := range reasonPids {
		reasons = append(reasons, reason)
	}
	sort.Strings(reasons)
	for _, reason := range reasons {
		pids := reasonPids[reason]
		parts := make([]string, len(pids))
		for i, pid := range pids {
			parts[i] = strconv.Itoa(pid)
		}
		remedy := "Re-run doctor"
		if strings.HasPrefix(reason, "lsof is not available:") {
			remedy = "Make lsof available and check PATH (normally includes /usr/sbin on macOS), then run `command -v lsof` and re-run doctor"
		}
		notes = append(notes, boundaryFailure{
			Boundary: "stale_harness",
			Subject:  "pid(s) " + strings.Join(parts, ", "),
			Detail:   fmt.Sprintf("could not check amq-acp pid(s) %s: %s", strings.Join(parts, ", "), reason),
			Remedy:   remedy,
		})
	}
	return notes
}

// staleInspectionNotes adds the incomplete-inspection advice: one
// non-failing note per failed step, naming the step. It never invents
// PIDs and never turns an incomplete inspection into a doctor failure.
func staleInspectionNotes(insp staleInspection) []boundaryFailure {
	var notes []boundaryFailure
	if insp.ListErr != nil {
		notes = append(notes, boundaryFailure{
			Boundary: "stale_harness",
			Subject:  "process list",
			Detail:   fmt.Sprintf("could not list amq-acp processes: %v", insp.ListErr),
			Remedy:   "Re-run doctor; if it repeats, run `ps -axo pid=,comm=` and look for amq-acp",
		})
	}
	if insp.PathErr != nil {
		notes = append(notes, boundaryFailure{
			Boundary: "stale_harness",
			Subject:  "installed amq-acp",
			Detail:   fmt.Sprintf("could not resolve the installed amq-acp: %v", insp.PathErr),
			Remedy:   "Reinstall amq so the amq-acp companion sits beside amq-remote, then re-run doctor",
		})
	} else if insp.IdentErr != nil {
		notes = append(notes, boundaryFailure{
			Boundary: "stale_harness",
			Subject:  "installed amq-acp",
			Detail:   fmt.Sprintf("could not stat the installed amq-acp: %v", insp.IdentErr),
			Remedy:   "Reinstall amq so the amq-acp companion sits beside amq-remote, then re-run doctor",
		})
	}
	return notes
}

// staleACPFailures names each amq-acp process whose executable was
// deleted. Its identity differs from the installed one and no file holds
// what it runs, so it is not a copy: it answers from a removed version.
func staleACPFailures(probes []staleProbe) []boundaryFailure {
	var out []boundaryFailure
	for _, p := range probes {
		if p.Deleted {
			out = append(out, boundaryFailure{
				Boundary: "stale_harness",
				Subject:  fmt.Sprintf("pid %d", p.PID),
				Detail:   fmt.Sprintf("amq-acp pid %d runs an executable that an upgrade deleted, so it answers from a removed version", p.PID),
				Remedy:   "Restart that amq-acp process so it runs the installed amq-acp",
			})
		}
	}
	return out
}

// noteStaleACP feeds the stale probe's advice into doctor's note closure.
// Both early and full doctor paths call it: a mailbox-only setup that never
// ran serve takes the early return, and that is exactly the setup that
// hits a stale harness. It never returns silently: a failed ps, an
// unresolvable installed amq-acp, or an unreadable identity each surface
// as one non-failing note, and the outcomes already collected are still
// reported. Only a process whose executable was deleted is a failure.
func noteStaleACP(fail, note func(boundary, subject, detail, remedy string)) {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	insp := staleACPInspect(ctx)
	path := insp.Path
	if insp.PathErr != nil {
		path = "the installed amq-acp"
	}
	for _, n := range staleInspectionNotes(insp) {
		note(n.Boundary, n.Subject, n.Detail, n.Remedy)
	}
	for _, n := range staleACPNotes(insp.Probes, path) {
		note(n.Boundary, n.Subject, n.Detail, n.Remedy)
	}
	for _, f := range staleACPFailures(insp.Probes) {
		fail(f.Boundary, f.Subject, f.Detail, f.Remedy)
	}
}
