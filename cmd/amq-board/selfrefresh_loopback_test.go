package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	v4, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = v4.Close() }()
	v6, err := listenLocalhostIPv6(v4.Addr().String())
	if err != nil || v6 == nil {
		t.Skipf("IPv6 loopback unavailable: listener=%v, err=%v", v6, err)
	}
	foreign := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})}
	defer func() { _ = foreign.Close() }()
	go func() { _ = foreign.Serve(v6) }()
	token := strings.Repeat("a", 32)
	record := serveRecord{URL: "http://" + v4.Addr().String(), Token: token}
	want := record.URL + "/" + token + "/"
	if got := boardServeStatusURL(record); got != want {
		t.Fatalf("foreign IPv6 listener produced localhost URL %q, want %q", got, want)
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

	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/"+token+"/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		w.WriteHeader(http.StatusOK)
	})}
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
