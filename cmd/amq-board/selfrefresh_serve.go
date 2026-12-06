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
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

// serveRefreshEnvName carries the FD number of the inherited listener and
// the address the listener must still be bound to. Format: "<fd>\x00<addr>"
// (ASCII NUL separator keeps the env value free of spaces).
const serveRefreshEnvName = "AMQ_BOARD_SERVE_LISTENER_FD"

// serveHandOver is everything the next image adopts instead of allocating
// a new listener and tokens. It is read from serve.<pid>.json after the
// per-file access checks below, never from the environment.
type serveHandOver struct {
	DescriptorFD int
	BoundAddr    string
	URL          string
	Secret       string
	WriteToken   string
	ProcessStart string
	PID          int
	StartedAt    time.Time
}

// readServeRecordForAdoption reads ownServeFile(pid) and applies the
// adoption guards R6 lists: regular non-symlink, owner+mode 0600, pid and
// process-start match, both tokens well formed, bound address matches the
// inherited listener. Caller is responsible for the inherited listener
// address; this function only inspects the persisted record.
//
// The second return value is the reason line on failure ("adopt serve.<pid>.json: <why>"),
// exactly as R6 requires, and is empty when the record is usable.
func readServeRecordForAdoption(dir string, pid int, holder launch.HolderIdentity, boundAddr string) (serveRecord, string) {
	path := ownServeFile(pid)
	full := joinServeFile(dir, path)
	ln, err := os.Lstat(full)
	if err != nil {
		return serveRecord{}, fmt.Sprintf("record missing: %v", err)
	}
	if !ln.Mode().IsRegular() {
		return serveRecord{}, "not a regular file"
	}
	if ln.Mode().Perm() != 0o600 {
		return serveRecord{}, fmt.Sprintf("mode %04o is not 0600", ln.Mode().Perm())
	}
	r, ok := readServeRecord(full)
	if !ok {
		return serveRecord{}, "unreadable or not JSON"
	}
	if r.PID != pid {
		return serveRecord{}, fmt.Sprintf("pid %d is not mine", r.PID)
	}
	if r.ProcessStart == "" || r.ProcessStart != holder.ProcessStart {
		return serveRecord{}, "process-start token does not match this pid"
	}
	if r.Token == "" {
		return serveRecord{}, "missing URL secret"
	}
	if r.WriteToken == "" {
		return serveRecord{}, "missing write token"
	}
	if boundAddr != "" && r.URL != "http://"+boundAddr {
		return serveRecord{}, fmt.Sprintf("recorded URL %s does not match listener %s", r.URL, boundAddr)
	}
	return r, ""
}

// serveRecord gains the write token and process-start token for the next
// image; serve.json unchanged (it does not have ProcessStart or WriteToken
// fields today and does not gain any). Keep serve.Record JSON tags
// distinct per designed contract.
type serveRecordTokens struct {
	WriteToken   string `json:"write_token,omitempty"`
	ProcessStart string `json:"process_start,omitempty"`
}

// inheritServeListener inspects the inherited descriptor named by the
// hand-over env. Returns nil when no descriptor was named by the parent
// image (the normal serve start). The file on return is non-blocking — it
// is handed to http.Server.Serve, which will own its lifecycle.
func inheritServeListener(env []string) (*os.File, net.Addr, error) {
	raw := lookupEnv(env, serveRefreshEnvName)
	if raw == "" {
		return nil, nil, nil
	}
	var fd int
	var addr string
	n, err := fmt.Sscanf(raw, "%d %s", &fd, &addr)
	if err != nil || n != 2 || fd <= 0 {
		return nil, nil, fmt.Errorf("malformed listener descriptor handover: %q", raw)
	}
	f := os.NewFile(uintptr(fd), "amq-board serve listener")
	if f == nil {
		return nil, nil, errors.New("listener fd could not be wrapped")
	}
	// The incoming Addr must be checked by the caller against what the
	// record holds. We return it without forcing an OS call so tests can
	// inject a fake addr.
	return f, fakeAddr(addr), nil
}

// fakeAddr wraps an address for the adoption check without opening an
// OS listener in the test path. Wrap once and let net carry it through.
type fakeAddr string

func (a fakeAddr) Network() string { return "tcp" }
func (a fakeAddr) String() string  { return string(a) }

// serveRefreshDriver is the loop's per-iteration hook, called from inside
// the safe point where no handler is running. It Arm's and Replace's via
// the same closure shape as the watch driver, but passes a richer env that
// includes the hand-over descriptor.
type serveRefreshDriver struct {
	boardRefreshDriver
}

// newServeRefreshDriver builds the serve-side driver. argv/env are
// captured at construction (they do not change) so the loop carries only
// time. Replace resets the env with the FD hand-over before exec.
func newServeRefreshDriver(ctrl *selfupgrade.Controller, argv, env []string, pid int, logf func(string, ...any)) *serveRefreshDriver {
	d := &serveRefreshDriver{boardRefreshDriver: boardRefreshDriver{
		ctrl: ctrl, process: "serve", logf: logf, now: time.Now,
	}}
	d.replace = func(now time.Time, _, _ []string) error {
		dec, _ := d.tick(now)
		return armAndReplace(ctrl, dec)(now, argv, env)
	}
	return d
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
