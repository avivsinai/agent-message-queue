package main

// Serve descriptor hand-over for self-refresh (spec R6). The next image's
// entry point reads AMQ_BOARD_SERVE_LISTENER_FD and, for a dual-loopback
// serve, AMQ_BOARD_SERVE_IPV6_LISTENER_FD. When the sealed serve.<pid>.json
// checks pass, the new serve adopts the same addresses, URL secret, action
// token, and process-start token it recorded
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
	"io"
	"net"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

// The hand-over env entries carry each inherited listener's FD number and
// bound address. Format: "<fd> <addr>".
const (
	serveRefreshEnvName     = "AMQ_BOARD_SERVE_LISTENER_FD"
	serveRefreshIPv6EnvName = "AMQ_BOARD_SERVE_IPV6_LISTENER_FD"
)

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
		return serveRecord{}, "record could not be opened"
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return serveRecord{}, "record metadata could not be read"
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
		return serveRecord{}, "record path ownership was not accepted"
	}
	decoder := json.NewDecoder(io.LimitReader(f, 64<<10))
	decoder.DisallowUnknownFields()
	var r serveRecord
	if err := decoder.Decode(&r); err != nil {
		return serveRecord{}, "record could not be decoded"
	}
	if trailing := struct{}{}; decoder.Decode(&trailing) != io.EOF {
		return serveRecord{}, "trailing data after adoption record"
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
	if boundAddr == "" {
		return serveRecord{}, "listener has no bound address"
	}
	if public, err := servePublicHost(boundAddr); err != nil || (r.URL != "http://"+boundAddr && r.URL != "http://"+public) {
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

// inheritServeListenerNamed inspects an inherited descriptor named by the
// hand-over env. The returned listener is the kernel's truth: it is
// materialized from the numeric FD via net.FileListener so the caller
// compares its Addr() to the recorded URL rather than whatever string
// the parent env claims. Malformed descriptor values are a typed
// refusal, mirrored by R1's "keep the running image" path.
//
// Returns nil listener (no hand-over env) when the parent was not started
// from a refreshed image.
func parseServeListenerFD(raw string) (int, error) {
	var fd int
	var addr string
	n, err := fmt.Sscanf(raw, "%d %s", &fd, &addr)
	if err != nil || n != 2 || fd < 3 {
		return 0, fmt.Errorf("malformed listener descriptor handover: %q", raw)
	}
	return fd, nil
}

func inheritServeListener(env []string) (net.Listener, error) {
	return inheritServeListenerNamed(env, serveRefreshEnvName)
}

func inheritServeIPv6Listener(env []string) (net.Listener, error) {
	return inheritServeListenerNamed(env, serveRefreshIPv6EnvName)
}

func inheritServeListenerNamed(env []string, name string) (net.Listener, error) {
	raw := lookupEnv(env, name)
	if raw == "" {
		return nil, nil
	}
	fd, err := parseServeListenerFD(raw)
	if err != nil {
		return nil, err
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
	_ = f.Close()
	// FileListener has its own duplicated descriptor; the inherited raw FD
	// retires above. Returning the concrete *net.TCPListener keeps every
	// later listener handover valid instead of hiding the concrete type.
	return ln, nil
}

// fakeAddr and the env-string comparison are no longer used here: the
// adopt check reads ln.Addr() just like the rest of the serve boot
// path. Kept only as documentation of why the previous text-compare
// design was wrong.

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
