package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Codex review of PR #1215: usage ran `git worktree list` on
// context.Background, so Ctrl-C could not cancel it and serve waited for
// that refresh forever. A cancelled refresh ends the git child promptly.
func TestUsageGitCallEndsWithTheRefresh(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX sh")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nexec /bin/sleep 120\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	env := board.Env{Dir: t.TempDir(), Now: time.Now, Run: execRunner{}}
	st := boardusage.Settings{Enabled: true, Config: boardusage.DefaultConfig(t.TempDir())}
	start := time.Now()
	withUsage(ctx, board.Model{}, env, st, nil, nil)
	// The contract is that usage returns when its refresh is cancelled, long
	// before the fake child would end; the 20 s bound keeps machine load out
	// of the measurement.
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Fatalf("usage returned %v after its refresh was cancelled; want within 20s", elapsed)
	}
}

// Codex review of PR #1215: usage reread ~/.amq/board.json on every refresh
// outside the last-good reload, so an edit serve refused still turned usage
// on. The usage settings travel in the accepted configuration.
func TestServeRefusedEditKeepsUsageSettings(t *testing.T) {
	home := t.TempDir()
	userPath := filepath.Join(home, ".amq", board.ConfigFile)
	if err := os.MkdirAll(filepath.Dir(userPath), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(s string) {
		if err := os.WriteFile(userPath, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	env := board.Env{Dir: dir, Now: time.Now, Run: noGit{}}
	l := &board.Live{
		Load: func() (board.FileConfig, []string) { return loadConfigFiles(dir, home) },
		Build: func(ctx context.Context, cfg board.FileConfig) board.Model {
			return withUsage(ctx, board.Model{}, env, cfg.Usage, nil, nil)
		},
		Now:  time.Now,
		Logf: func(string, ...any) {},
	}
	usageOn := func() bool {
		host := "127.0.0.1:1"
		rec := httptest.NewRecorder()
		l.Handler("tok", host).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+host+"/tok/model.json", nil))
		var m board.Model
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m.Usage != nil
	}
	write(`{"usage": {"enabled": false}}`)
	l.Refresh(context.Background())
	if usageOn() {
		t.Fatal("usage read while disabled")
	}
	write(`{"liveness_window": "soon", "usage": {"enabled": true}}`)
	l.Refresh(context.Background())
	if usageOn() {
		t.Fatal("a refused edit turned usage on")
	}
}

// A running serve publishes ~/.amq/board/serve.json, private to the user,
// with what a local client needs; its shutdown removes it.
func TestServeFileIsWrittenPrivateAndRemovedOnShutdown(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	want := serveRecord{URL: "http://127.0.0.1:4242", Token: "abc123", PID: os.Getpid(), StartedAt: time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC), StoreDigest: "store-hash"}

	if err := writeServeFile(want); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".amq", "board", "serve.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"url", "token", "pid", "started_at"} {
		if _, ok := fields[k]; !ok {
			t.Fatalf("serve.json lacks %q: %s", k, data)
		}
	}
	var got serveRecord
	if err := json.Unmarshal(data, &got); err != nil || got != want {
		t.Fatalf("serve.json = %+v (%v), want %+v", got, err, want)
	}

	removeServeFile(want.PID)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("serve.json still there after shutdown: %v", err)
	}
}

// Stopping the serve that serve.json names leaves the record of another
// running serve in place (audit 2026-11-10).
func TestStoppingOneServeKeepsAnotherDiscoverable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	first := serveRecord{URL: "http://127.0.0.1:1", Token: "a", PID: os.Getpid(), StartedAt: time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)}
	second := serveRecord{URL: "http://127.0.0.1:2", Token: "b", PID: os.Getpid() + 1, StartedAt: first.StartedAt.Add(time.Minute)}
	for _, r := range []serveRecord{first, second} {
		if err := writeServeFile(r); err != nil {
			t.Fatal(err)
		}
	}
	removeServeFile(second.PID)
	got, ok := readServeRecord(filepath.Join(home, ".amq", "board", "serve.json"))
	if !ok || got != first {
		t.Fatalf("serve.json = %+v (%v), want %+v", got, ok, first)
	}
}

func TestServeAnnouncementWithholdsTokenOffTerminal(t *testing.T) {
	const host, secret, record = "127.0.0.1:1234", "open-secret", "/private/board/serve.json"
	terminal := serveAnnouncement(host, secret, record, true)
	if !strings.Contains(terminal, "http://"+host+"/"+secret+"/") {
		t.Fatalf("terminal announcement = %q", terminal)
	}
	nonTerminal := serveAnnouncement(host, secret, record, false)
	if !strings.Contains(nonTerminal, host) || !strings.Contains(nonTerminal, record) || strings.Contains(nonTerminal, secret) {
		t.Fatalf("non-terminal announcement = %q", nonTerminal)
	}
}

func TestServeRecordCarriesStoreDigest(t *testing.T) {
	raw, err := json.Marshal(serveRecord{StoreDigest: "01234567"})
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	if record["store_digest"] != "01234567" {
		t.Fatalf("serve record = %s", raw)
	}
}

func TestServeRecordKeepsReleasedLoopbackForm(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	record := serveRecord{URL: serveStoredURL(ln.Addr().String()), Token: strings.Repeat("a", 32), PID: os.Getpid()}
	if err := writeServeFile(record); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(home, ".amq", "board", "serve.json"))
	if err != nil {
		t.Fatal(err)
	}
	var written serveRecord
	if err := json.Unmarshal(raw, &written); err != nil {
		t.Fatal(err)
	}
	if written.URL != "http://"+ln.Addr().String() || !regexp.MustCompile(`^http://127\.0\.0\.1:\d+$`).MatchString(written.URL) {
		t.Fatalf("stored URL = %q", written.URL)
	}
}

type serveListenerStub struct{ addr net.Addr }

func (s serveListenerStub) Accept() (net.Conn, error) { panic("not a serving fixture") }
func (s serveListenerStub) Close() error              { return nil }
func (s serveListenerStub) Addr() net.Addr            { return s.addr }

func TestChooseServeIPv6(t *testing.T) {
	v4 := serveListenerStub{addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 4242}}
	v6 := serveListenerStub{addr: &net.TCPAddr{IP: net.IPv6loopback, Port: 4242}}
	for _, tc := range []struct {
		name                    string
		adopted, refreshHandoff bool
		inherited               net.Listener
		want                    serveIPv6Source
	}{
		{name: "fresh serve binds fresh IPv6", inherited: nil, want: serveIPv6Fresh},
		{name: "adopted dual serve inherits IPv6", adopted: true, refreshHandoff: true, inherited: v6, want: serveIPv6Inherited},
		{name: "adopted IPv4 only serve stays IPv4", adopted: true, refreshHandoff: true, want: serveIPv6Absent},
		{name: "failed adoption never binds fresh IPv6", refreshHandoff: true, inherited: v6, want: serveIPv6Absent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := chooseServeIPv6(tc.adopted, tc.refreshHandoff, tc.inherited, v4); got != tc.want {
				t.Fatalf("chooseServeIPv6 = %v, want %v", got, tc.want)
			}
		})
	}
}

// Review finding on the passkey design: signed answers must work on a computer
// without IPv6, and an uncertain bind error must still refuse them.
func TestOnlyProvenAbsenceMeansNoIPv6(t *testing.T) {
	for err, want := range map[error]bool{
		&net.OpError{Op: "listen", Err: os.NewSyscallError("bind", syscall.EADDRNOTAVAIL)}:  true,
		&net.OpError{Op: "listen", Err: os.NewSyscallError("socket", syscall.EAFNOSUPPORT)}: true,
		&net.OpError{Op: "listen", Err: os.NewSyscallError("bind", syscall.EADDRINUSE)}:     false,
		&net.OpError{Op: "listen", Err: os.NewSyscallError("bind", syscall.EACCES)}:         false,
		nil: false,
	} {
		if got := noIPv6(err); got != want {
			t.Fatalf("noIPv6(%v) = %t", err, got)
		}
	}
}

func TestServeHoldsLocalhostIPv6Port(t *testing.T) {
	squat, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	defer func() { _ = squat.Close() }()
	_, port, _ := net.SplitHostPort(squat.Addr().String())
	if v6, err := listenLocalhostIPv6(net.JoinHostPort("127.0.0.1", port)); err == nil {
		_ = v6.Close()
		t.Fatal("serve accepted a localhost IPv6 port held by another program")
	}
	_ = squat.Close()
	v6, err := listenLocalhostIPv6(net.JoinHostPort("127.0.0.1", port))
	if err != nil || v6 == nil {
		t.Fatalf("free IPv6 port: listener=%v err=%v", v6, err)
	}
	_ = v6.Close()

	// Review finding: `passkey add --address` named a port that serve refuses.
	// Another program can take the port first, so ask again then.
	var free int
	var held net.Listener
	for range 20 {
		free = freeServePort()
		if held, err = net.Listen("tcp6", net.JoinHostPort("::1", strconv.Itoa(free))); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	if got := freeServePort(); got == free {
		t.Fatalf("port %d is held on [::1], but freeServePort names it", got)
	}
}
