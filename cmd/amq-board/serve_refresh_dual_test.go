package main

import (
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestServeRefreshCarriesBothLoopbackListeners(t *testing.T) {
	v4, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	v6, err := listenLocalhostIPv6(v4.Addr().String())
	if err != nil || v6 == nil {
		_ = v4.Close()
		t.Skipf("IPv6 loopback unavailable: listener=%v, err=%v", v6, err)
	}
	token := strings.Repeat("a", 32)
	_, port, err := net.SplitHostPort(v4.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	record := serveRecord{URL: "http://127.0.0.1:" + port, Token: token}
	admitted := newServeAdmissions()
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
	srv := &http.Server{Handler: admitted.wrap(page)}
	defer func() { _ = srv.Close() }()
	v4Done := make(chan error, 1)
	v6Done := make(chan error, 1)
	running := srv
	go func() { v4Done <- running.Serve(v4) }()
	go func() { v6Done <- running.Serve(v6) }()

	ctrl := &recordingRefreshController{replaceErr: errors.New("injected exec refusal")}
	nextV4, nextV6, outcome := stepBoardServeRefresh(serveRefreshInput{
		srv: &srv, ln: v4, v6: v6, admitted: admitted,
		refresh: refreshFixtureDriverLog(ctrl, t.Logf), logf: t.Logf, drainTimeout: time.Second,
		receiveStopped:     func() { <-v4Done },
		receiveIPv6Stopped: func() { <-v6Done },
	})
	if outcome != serveResumedOld || nextV4 == nil || nextV6 == nil {
		t.Fatalf("outcome=%v IPv4=%v IPv6=%v; want both listeners resumed", outcome, nextV4, nextV6)
	}
	if lookupEnv(ctrl.env, serveRefreshEnvName) == "" || lookupEnv(ctrl.env, serveRefreshIPv6EnvName) == "" {
		t.Fatalf("hand-over env lacks a listener: IPv4=%q IPv6=%q", lookupEnv(ctrl.env, serveRefreshEnvName), lookupEnv(ctrl.env, serveRefreshIPv6EnvName))
	}
	if nextV4.Addr().String() != v4.Addr().String() || nextV6.Addr().String() != v6.Addr().String() {
		t.Fatalf("listener addresses changed: IPv4 %q -> %q, IPv6 %q -> %q", v4.Addr(), nextV4.Addr(), v6.Addr(), nextV6.Addr())
	}
	go func() { _ = srv.Serve(nextV4) }()
	go func() { _ = srv.Serve(nextV6) }()

	want := "http://localhost:" + port + "/" + token + "/"
	if got := boardServeStatusURL(record); got != want {
		t.Fatalf("dual resume status URL = %q, want %q", got, want)
	}
	client := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}, Timeout: 2 * time.Second}
	response, err := client.Get(want)
	if err != nil {
		t.Fatalf("old localhost link after resume: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("old localhost link status = %d", response.StatusCode)
	}
}
