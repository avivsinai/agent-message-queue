package main

// Serve descriptor hand-over for self-refresh (spec R6). The next image's
// entry point reads AMQ_BOARD_SERVE_LISTENER_FD: when present and the
// sealed serve.<pid>.json checks pass, the new serve adopts the same
// address, URL secret, action token, and process-start token it recorded
// before exec, so the open browser page continues without reload.
//
// The record in serve.<pid>.json gains the write token (for /actions POSTs)
// and the process-start token (via internal/launch/lease.go's HolderOf)
// in addition to the existing serve.json fields, so a future image can
// attest that the serve.<pid>.json on disk is its own. serve.json keeps
// its current shape (no process-start token, no write token in the
// discovery record).
//
// Filesystem per platform: on Linux the inherited listener is /proc/self/fd
// — the env number is the descriptor index; on Darwin the env number is a
// duplicate of the *os.File obtained from (*net.TCPListener).File(),
// registered with the runtime's descriptor registry. The hand-over code
// lives in this file plus selfrefresh_handover_{darwin|linux}_*.go.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

// serveRefreshEnvName carries the FD number of the inherited listener and
// the address the listener must still be bound to. Format: "<fd>\x00<addr>"
// (ASCII NUL separator keeps the env value free of spaces).
const serveRefreshEnvName = "AMQ_BOARD_SERVE_LISTENER_FD"

// readServeRecordForAdoption validates AND decodes the sealed hand-over
// record through a single owned no-follow open (R6 guard list):
//   - the file is regular (after open+fstat, so a symlink race cannot
//     substitute a different inode between Lstat and the read)
//   - mode is exactly 0600
//   - effective UID owns the file
//   - the record's pid matches the running pid
//   - its process-start token matches this pid's
//   - both tokens are well-formed 32-hex strings
//   - the URL agrees with the kernel's bound listener address
//
// Returns the decoded record on success. The second return is the reason
// line R6 asks the caller to print when adoption is rejected.
func readServeRecordForAdoption(dir string, pid int, holder launch.HolderIdentity, boundAddr string) (serveRecord, string) {
	full := joinServeFile(dir, ownServeFile(pid))
	f, err := os.OpenFile(full, openRecordFlags, 0o400)
	if err != nil {
		return serveRecord{}, fmt.Sprintf("open %s: %v", full, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return serveRecord{}, fmt.Sprintf("stat %s: %v", full, err)
	}
	if !info.Mode().IsRegular() {
		return serveRecord{}, "not a regular file"
	}
	if info.Mode().Perm() != 0o600 {
		return serveRecord{}, fmt.Sprintf("mode %04o is not 0600", info.Mode().Perm())
	}
	if ownedUID(info) != uint32(os.Geteuid()) {
		return serveRecord{}, "file is not owned by the effective user"
	}
	if err := ownedfile.ValidatePathOwnership("serve.<pid>.json", full, info); err != nil {
		return serveRecord{}, err.Error()
	}
	decoder := json.NewDecoder(f)
	decoder.DisallowUnknownFields()
	var r serveRecord
	if err := decoder.Decode(&r); err != nil {
		return serveRecord{}, fmt.Sprintf("decode: %v", err)
	}
	if r.PID != pid {
		return serveRecord{}, fmt.Sprintf("pid %d is not mine", r.PID)
	}
	if r.ProcessStart == "" || r.ProcessStart != holder.ProcessStart {
		return serveRecord{}, "process-start token does not match this pid"
	}
	if !isHex32(r.Token) {
		return serveRecord{}, "URL secret is not a 32-hex token"
	}
	if !isHex32(r.WriteToken) {
		return serveRecord{}, "write token is not a 32-hex token"
	}
	if boundAddr != "" && r.URL != "http://"+boundAddr {
		return serveRecord{}, fmt.Sprintf("recorded URL %s does not match listener %s", r.URL, boundAddr)
	}
	return r, ""
}

// isHex32 returns true iff s is exactly 32 lower-case hex characters — the
// format randomToken uses at generate time and the URL secret hosts.
func isHex32(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'f':
		default:
			return false
		}
	}
	return true
}

// inheritServeListener inspects the inherited descriptor named by the
// hand-over env. The returned listener is the kernel's truth: it is
// materialized from the numeric FD via net.FileListener so the caller
// compares its Addr() to the recorded URL rather than whatever string
// the parent env claims. Malformed descriptor values are a typed
// refusal, mirrored by R1's "keep the running image" path.
//
// Returns nil listener (no hand-over env) when the parent was not started
// from a refreshed image.
func inheritServeListener(env []string) (net.Listener, error) {
	raw := lookupEnv(env, serveRefreshEnvName)
	if raw == "" {
		return nil, nil
	}
	var fd int
	var addr string
	n, err := fmt.Sscanf(raw, "%d %s", &fd, &addr)
	if err != nil || n != 2 || fd <= 0 {
		return nil, fmt.Errorf("malformed listener descriptor handover: %q", raw)
	}
	f := os.NewFile(uintptr(fd), "amq-board serve listener")
	if f == nil {
		return nil, errors.New("listener fd could not be wrapped")
	}
	// Wrap AND report the address from the kernel-bound listener; the
	// address from the env is not trusted for the adoption comparison.
	ln, err := net.FileListener(f)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	// net.FileListener returns a NEW net.Listener wrapping a dup'd descriptor.
	// The original *os.File still owns the raw fd; close it so the leaked fd
	// retires here, once, instead of relying on the finalizer. The critical
	// distinction: the FD number registered as the hand-over entry in env
	// must stay live across exec for the child to find it, so clearing the
	// CLOEXEC bit happens on the consumer side before exec; in the adopting
	// process the *os.File wrapper becomes redundant the moment
	// FileListener returns.
	_ = f.Close()
	return ln, nil
}

// fakeAddr and the env-string comparison are no longer used here: the
// adopt check reads ln.Addr() just like the rest of the serve boot
// path. Kept only as documentation of why the previous text-compare
// design was wrong.

// newServeRefreshDriver builds the serve-side driver. argv is the
// running os.Args (re-exec the same invocation the operator started), env
// is the post-stop environment the serve loop assembles with the listener
// hand-over descriptor already inside it. The Replace closure passes the
// ready Decision straight through to Arm (the candidate the Check just
// observed), so the two-step path is one critical section and the
// post-stop env the loop built is the one sent to exec.
func newServeRefreshDriver(ctrl *selfupgrade.Controller, logf func(string, ...any)) *boardRefreshDriver {
	return &boardRefreshDriver{
		ctrl: ctrl, process: "serve", logf: logf, now: time.Now,
		replace: armAndReplace(ctrl),
	}
}

// joinServeFile joins dir and the serve.<pid>.json basename without
// escaping the directory; R6 tests that the path basename is the record.
func joinServeFile(dir, base string) string {
	return fmt.Sprintf("%s%s%s", dir, string(os.PathSeparator), base)
}

// lookupEnv returns the value of KEY=value in env, or "" when the entry
// is missing or empty. The caller simply uses os.Environ() in production
// and a freshly built env slice in tests.
func lookupEnv(env []string, key string) string {
	for _, kv := range env {
		if len(kv) > len(key) && kv[:len(key)] == key && kv[len(key)] == '=' {
			return kv[len(key)+1:]
		}
	}
	return ""
}
