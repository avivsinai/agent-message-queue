package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestServeStatusKeepsRunningIPv4OnlyLink(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("a", 32)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})}
	defer func() { _ = srv.Close() }()
	go func() { _ = srv.Serve(ln) }()
	record := serveRecord{URL: "http://" + ln.Addr().String(), Token: token}
	want := record.URL + "/" + token + "/"
	if got := boardServeStatusURL(record); got != want {
		t.Fatalf("running IPv4-only status URL = %q, want %q", got, want)
	}
}

func TestServeStatusRefusesForeignIPv6Listener(t *testing.T) {
	token := strings.Repeat("a", 32)
	board4 := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == board.LoopbackProofPath {
			board.ServeLoopbackProof(w, r, token)
			return
		}
		w.WriteHeader(http.StatusOK)
	})}
	defer func() { _ = board4.Close() }()
	var challenges []string
	for _, relay := range []bool{false, true} {
		v4, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = board4.Serve(v4) }()
		v6, err := listenLocalhostIPv6(v4.Addr().String())
		if err != nil || v6 == nil {
			_ = v4.Close()
			t.Skipf("IPv6 loopback unavailable: listener=%v, err=%v", v6, err)
		}
		var seen []string
		var mu sync.Mutex
		proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: v4.Addr().String()})
		foreign := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seen = append(seen, fmt.Sprint(r.URL.String(), r.Header))
			mu.Unlock()
			if relay {
				proxy.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Security-Policy", "default-src 'none'")
			w.WriteHeader(http.StatusOK)
		})}
		go func() { _ = foreign.Serve(v6) }()
		record := serveRecord{URL: "http://" + v4.Addr().String(), Token: token}
		want := record.URL + "/" + token + "/"
		got := boardServeStatusURL(record)
		_ = foreign.Close()
		_ = v4.Close()
		if got != want {
			t.Fatalf("relay=%v: foreign IPv6 listener produced %q, want %q", relay, got, want)
		}
		mu.Lock()
		if len(seen) == 0 || strings.Contains(strings.Join(seen, "\n"), token) {
			t.Fatalf("relay=%v: foreign IPv6 listener saw %q; want a challenge without the token", relay, seen)
		}
		challenges = append(challenges, seen[0])
		mu.Unlock()
	}
	if challenges[0] == challenges[1] {
		t.Fatalf("status reused its loopback challenge: %q", challenges[0])
	}
}

// A localhost link issued before refresh must reach either loopback listener
// after both listener descriptors are adopted on the same port.
func TestServeRefreshKeepsLiveLocalhostLink(t *testing.T) {
	v4, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = v4.Close() }()
	oldV6, err := listenLocalhostIPv6(v4.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if oldV6 == nil {
		t.Skip("IPv6 loopback is unavailable")
	}
	defer func() { _ = oldV6.Close() }()

	pid := os.Getpid()
	holder, err := launch.HolderOf(pid)
	if err != nil {
		t.Skipf("process-start token unavailable on this platform: %v", err)
	}
	_, port, err := net.SplitHostPort(v4.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("a", 32)
	record := serveRecord{
		URL: "http://localhost:" + port, Token: token, PID: pid,
		ProcessStart: holder.ProcessStart, WriteToken: strings.Repeat("b", 32),
	}
	dir := filepath.Join(t.TempDir(), "board")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ownServeFile(pid)), data, 0o600); err != nil {
		t.Fatal(err)
	}

	dup, err := listenerDup(v4)
	if err != nil {
		t.Fatal(err)
	}
	inherited, err := net.FileListener(dup)
	_ = dup.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, reason := readServeRecordForAdoption(dir, pid, holder, inherited.Addr().String()); reason != "" {
		_ = inherited.Close()
		t.Fatalf("localhost hand-over record rejected: %s", reason)
	}
	v6Dup, err := listenerDup(oldV6)
	if err != nil {
		_ = inherited.Close()
		t.Fatal(err)
	}
	v6, err := net.FileListener(v6Dup)
	_ = v6Dup.Close()
	if err != nil {
		_ = inherited.Close()
		t.Fatal(err)
	}
	if !sameServeLoopbackPort(inherited, v6) {
		_ = inherited.Close()
		_ = v6.Close()
		t.Fatal("inherited listeners do not share the loopback port")
	}

	page := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == board.LoopbackProofPath {
			board.ServeLoopbackProof(w, r, token)
			return
		}
		if r.URL.Path != "/"+token+"/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		w.WriteHeader(http.StatusOK)
	})
	srv := &http.Server{Handler: page}
	defer func() { _ = srv.Close() }()
	go func() { _ = srv.Serve(inherited) }()
	go func() { _ = srv.Serve(v6) }()
	wantStatusURL := "http://localhost:" + port + "/" + token + "/"
	if got := boardServeStatusURL(record); got != wantStatusURL {
		t.Fatalf("live transitional localhost status URL = %q, want %q", got, wantStatusURL)
	}
	refreshedRecord := record
	refreshedRecord.URL = "http://127.0.0.1:" + port
	if got := boardServeStatusURL(refreshedRecord); got != wantStatusURL {
		t.Fatalf("proven dual-loopback status URL = %q, want %q", got, wantStatusURL)
	}
	for _, host := range []string{"localhost:" + port, "127.0.0.1:" + port, "[::1]:" + port} {
		client := &http.Client{
			Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
			Timeout:   2 * time.Second,
		}
		response, err := client.Get(fmt.Sprintf("http://%s/%s/", host, token))
		if err != nil {
			t.Fatalf("GET refreshed %s: %v", host, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("GET refreshed %s: status %d", host, response.StatusCode)
		}
	}
}
