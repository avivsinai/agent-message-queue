package main

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

const (
	passkeyAddCommand = "amq-board passkey add"
	// passkeyAddressPath starts the path of a registration on the private
	// HTTPS address of a board. The one-time token follows it.
	passkeyAddressPath   = "/passkey/"
	passkeyForwardLimit  = 64 << 10
	passkeyForwardWait   = 10 * time.Second
	passkeyCeremonyBytes = 4 << 10
)

// passkeyForward lets one running board forward one exact path to a waiting
// `passkey add`. It holds no board token and no key. It counts only while the
// board, the command and the time limit are all live. Where processStart is
// empty, a reused pid of the board or of the command is not detected.
type passkeyForward struct {
	BoardPID     int       `json:"board_pid"`
	BoardStart   string    `json:"board_start,omitempty"`
	CommandPID   int       `json:"command_pid"`
	CommandStart string    `json:"command_start,omitempty"`
	Address      string    `json:"address"`
	Path         string    `json:"path"`
	Port         int       `json:"port"`
	Expires      time.Time `json:"expires"`
}

func passkeyCeremonyFile(boardPID int) string { return fmt.Sprintf("passkey.%d.json", boardPID) }

// processStart is the start token of a process, and empty on a system that
// does not report one.
func processStart(pid int) string {
	holder, err := launch.HolderOf(pid)
	if err != nil {
		return ""
	}
	return holder.ProcessStart
}

// sameLiveProcess reports whether pid still is the recorded process.
func sameLiveProcess(pid int, start string) bool {
	if start == "" && runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return pidAlive(pid)
	}
	return start != "" && processStart(pid) == start
}

// liveServes returns every sealed record whose exact process is still running.
func liveServes() ([]serveRecord, error) {
	home, err := amqhome.Dir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(home, "board")
	paths, err := filepath.Glob(filepath.Join(dir, "serve.*.json"))
	if err != nil {
		return nil, err
	}
	var running []serveRecord
	for _, path := range paths {
		record, ok := readServeRecord(path)
		if ok && path == filepath.Join(dir, ownServeFile(record.PID)) && sameLiveProcess(record.PID, record.ProcessStart) {
			running = append(running, record)
		}
	}
	return running, nil
}

// proxiedServes returns the running boards that have a private HTTPS address.
func proxiedServes() ([]serveRecord, error) {
	running, err := liveServes()
	var proxied []serveRecord
	for _, record := range running {
		if record.ProxyOrigin != "" {
			proxied = append(proxied, record)
		}
	}
	return proxied, err
}

// proxyAddresses returns each private HTTPS address of the running boards once.
func proxyAddresses() ([]string, error) {
	running, err := proxiedServes()
	addresses := make([]string, 0, len(running))
	for _, record := range running {
		addresses = append(addresses, record.ProxyOrigin)
	}
	slices.Sort(addresses)
	return slices.Compact(addresses), err
}

// passkeyAddress returns the board address that --address names, and nothing
// for localhost. Every refusal names one command that works when pasted.
func passkeyAddress(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	parsed, parseErr := url.Parse(raw)
	plain := parseErr == nil && parsed.Scheme == "http"
	if plain && parsed.Hostname() == localhostName && strings.Trim(parsed.Path, "/") == "" {
		return "", nil
	}
	addresses, err := proxyAddresses()
	if err != nil {
		return "", err
	}
	address, invalid := board.ParseProxyOrigin(raw)
	if invalid == nil && slices.Contains(addresses, address) {
		return address, nil
	}
	if plain {
		// A phone has passkeys only on an HTTPS page.
		invalid = errors.New("a passkey needs an https address")
		address, _ = board.ParseProxyOrigin("https://" + parsed.Host)
	}
	next := "run '" + passkeyAddCommand + "' for a key on this computer"
	if slices.Contains(addresses, address) {
		addresses = []string{address}
	}
	if len(addresses) != 0 {
		next = "run '" + passkeyAddCommand + " --address " + addresses[0] + "'"
	} else if address != "" {
		next = fmt.Sprintf("run 'amq-board serve --port %d --proxy-origin %s' in your project and keep it open, let your HTTPS proxy forward to that port, then add the passkey in another terminal", freeServePort(), address)
	}
	if invalid != nil {
		return "", exitcode.UsageError("--address %q: %v; %s", raw, invalid, next)
	}
	return "", exitcode.ActionRequiredError("no running board has the address %s; %s", address, next)
}

// freeServePort is a port that `serve --port` accepts now: serve holds it on
// both localhost addresses.
func freeServePort() int {
	const first = 8765
	for port := first; port < first+100; port++ {
		v4, err := listenServe(port)
		if err != nil {
			continue
		}
		v6, err := listenLocalhostIPv6(v4.Addr().String())
		_ = v4.Close()
		if v6 != nil {
			_ = v6.Close()
		}
		if err == nil {
			return port
		}
	}
	return first
}

// addressHost is the page host of a board address. It is the relying party of
// the keys that sign there.
func addressHost(address string) string {
	parsed, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

// publishPasskeyCeremony tells every running board of the page's address where
// the page waits. The last command wins. The returned function withdraws the
// records.
func publishPasskeyCeremony(page *passkeyPage, port int, expires time.Time) (func(), error) {
	running, err := proxiedServes()
	if err != nil {
		return nil, err
	}
	pid := os.Getpid()
	var boards []int
	withdraw := func() {
		_ = withServeLock(func(dir string) error {
			for _, boardPID := range boards {
				if record, err := readPasskeyCeremony(dir, boardPID); err == nil && record.Path == page.path() {
					_ = os.Remove(filepath.Join(dir, passkeyCeremonyFile(boardPID)))
				}
			}
			return nil
		})
	}
	err = withServeLock(func(dir string) error {
		for _, record := range running {
			if record.ProxyOrigin != page.address {
				continue
			}
			raw, err := json.Marshal(passkeyForward{BoardPID: record.PID, BoardStart: record.ProcessStart, CommandPID: pid, CommandStart: processStart(pid),
				Address: page.address, Path: page.path(), Port: port, Expires: expires})
			if err != nil {
				return err
			}
			if _, err := fsq.WriteStateFile(dir, passkeyCeremonyFile(record.PID), append(raw, '\n'), 0o600); err != nil {
				return err
			}
			boards = append(boards, record.PID)
		}
		return nil
	})
	if err == nil && len(boards) == 0 {
		err = exitcode.ActionRequiredError("the board with the address %s stopped; start it again", page.address)
	}
	if err != nil {
		withdraw()
		return nil, err
	}
	return withdraw, nil
}

func readPasskeyCeremony(dir string, boardPID int) (passkeyForward, error) {
	path := filepath.Join(dir, passkeyCeremonyFile(boardPID))
	file, info, err := fsq.OpenRegularNoFollowBounded(path, passkeyCeremonyBytes)
	if err != nil {
		return passkeyForward{}, err
	}
	defer func() { _ = file.Close() }()
	// Windows has no mode bits.
	if runtime.GOOS != "windows" {
		if err := ownedfile.ValidatePathOwnership("passkey registration record", path, info); err != nil {
			return passkeyForward{}, err
		}
		if info.Mode().Perm() != 0o600 {
			return passkeyForward{}, fmt.Errorf("%s: mode is %04o, want 0600", path, info.Mode().Perm())
		}
	}
	var record passkeyForward
	decoder := json.NewDecoder(io.LimitReader(file, passkeyCeremonyBytes))
	decoder.DisallowUnknownFields()
	return record, decoder.Decode(&record)
}

// livePasskeyCeremony returns the registration that waits for this board.
func livePasskeyCeremony(boardPID int, address string, now time.Time) (passkeyForward, bool) {
	home, err := amqhome.Dir()
	if err != nil {
		return passkeyForward{}, false
	}
	record, err := readPasskeyCeremony(filepath.Join(home, "board"), boardPID)
	live := err == nil && record.BoardPID == boardPID && record.BoardStart == processStart(boardPID) && record.Address == address &&
		len(record.Path) > len(passkeyAddressPath) && record.Port > 0 && record.Port <= 65535 &&
		now.Before(record.Expires) && sameLiveProcess(record.CommandPID, record.CommandStart)
	return record, live
}

// forwardPasskeyCeremony serves the registration page on the private HTTPS
// address of this board: GET and POST on the one path of the live record go to
// the waiting command, and nothing else does. The board stores no key.
func forwardPasskeyCeremony(address string, now func() time.Time) func(http.ResponseWriter, *http.Request) bool {
	client := &http.Client{
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		Timeout:       passkeyForwardWait,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	again := " Run '" + passkeyAddCommand + " --address " + address + "' in your terminal for a new one."
	boardPID := os.Getpid()
	return func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.URL.Path, passkeyAddressPath) {
			return false
		}
		record, live := livePasskeyCeremony(boardPID, address, now())
		if !live || subtle.ConstantTimeCompare([]byte(r.URL.EscapedPath()), []byte(record.Path)) != 1 || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.Error(w, "This link was used or its time is over."+again, http.StatusNotFound)
			return true
		}
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			w.Header().Set("Allow", "GET, POST")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return true
		}
		if origins := r.Header.Values("Origin"); r.Method == http.MethodPost && (len(origins) != 1 || origins[0] != address) {
			http.Error(w, "wrong origin", http.StatusForbidden)
			return true
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, passkeyForwardLimit))
		if err != nil {
			http.Error(w, "unreadable registration", http.StatusBadRequest)
			return true
		}
		target := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(record.Port)) + record.Path
		request, err := http.NewRequestWithContext(r.Context(), r.Method, target, bytes.NewReader(body))
		if err != nil {
			http.Error(w, "the registration could not be forwarded", http.StatusBadGateway)
			return true
		}
		// The command checks the host and the origin again.
		request.Host = r.Host
		request.Header.Set("Origin", r.Header.Get("Origin"))
		response, err := client.Do(request)
		if err != nil {
			http.Error(w, "The command in the terminal ended."+again, http.StatusBadGateway)
			return true
		}
		defer func() { _ = response.Body.Close() }()
		reply, err := io.ReadAll(io.LimitReader(response.Body, passkeyForwardLimit+1))
		if err != nil || len(reply) > passkeyForwardLimit || response.StatusCode >= 300 && response.StatusCode < 400 {
			http.Error(w, "the command in the terminal gave no usable answer", http.StatusBadGateway)
			return true
		}
		for _, name := range []string{"Content-Type", "Content-Security-Policy"} {
			w.Header().Set(name, response.Header.Get(name))
		}
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(reply)
		return true
	}
}
