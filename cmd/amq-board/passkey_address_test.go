package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

const passkeyTestAddress = "https://mac.example.ts.net"

// passkeyTestBoard registers this process as a running board with address and
// returns the board's handler as a browser behind the HTTPS proxy reaches it.
func passkeyTestBoard(t *testing.T, address string) *http.Client {
	t.Helper()
	pid := os.Getpid()
	if err := writeServeFile(serveRecord{URL: "http://127.0.0.1:4100", Token: "read", PID: pid, StartedAt: time.Now(), ProcessStart: processStart(pid), ProxyOrigin: address}); err != nil {
		t.Fatal(err)
	}
	live := &board.Live{ProxyOrigin: address, PasskeyCeremony: forwardPasskeyCeremony(address, time.Now)}
	handler := live.Handler("read", "localhost:4100")
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		request := httptest.NewRequest(r.Method, r.URL.String(), r.Body)
		request.Header = r.Header
		if r.Host != "" {
			request.Host = r.Host
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response.Result(), nil
	})}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func passkeyTestStatus(t *testing.T, browser *http.Client, method, link string, header map[string]string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(method, link, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range header {
		request.Header.Set(name, value)
	}
	request.Host = header["Host"]
	response, err := browser.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(body)
}

// The phone has no board token yet, so the running board forwards the one-time
// link to the waiting command, and only that link.
func TestPasskeyAddOnTheBoardAddress(t *testing.T) {
	clearPasskeyOwnerEnv(t)
	file := passkeyTestFile(t)
	browser := passkeyTestBoard(t, passkeyTestAddress)
	record := filepath.Join(filepath.Dir(file.Path()), "board", passkeyCeremonyFile(os.Getpid()))
	link := ""
	output, err := passkeyCeremonyAt(t, file, "iPhone", passkeyTestAddress, browser, func(code string) string {
		waiting, err := readPasskeyCeremony(filepath.Dir(record), os.Getpid())
		if err != nil {
			t.Error(err)
			return code + "\n"
		}
		link = passkeyTestAddress + waiting.Path
		for _, tc := range []struct {
			name, method, link string
			header             map[string]string
			want               int
		}{
			{"second page", "GET", link, nil, http.StatusGone},
			{"wrong origin", "POST", link, map[string]string{"Origin": "https://evil.example.ts.net"}, http.StatusForbidden},
			{"second key", "POST", link, map[string]string{"Origin": passkeyTestAddress}, http.StatusConflict},
			{"wrong host", "GET", link, map[string]string{"Host": "evil.example.ts.net"}, http.StatusForbidden},
			{"localhost page", "GET", link, map[string]string{"Host": "localhost:4100"}, http.StatusNotFound},
			{"longer path", "GET", link + "/x", nil, http.StatusNotFound},
			{"query", "GET", link + "?x", nil, http.StatusNotFound},
			{"other method", "PUT", link, nil, http.StatusMethodNotAllowed},
		} {
			if got, body := passkeyTestStatus(t, browser, tc.method, tc.link, tc.header); got != tc.want || strings.Contains(body, code) {
				t.Errorf("%s HTTP %d, want %d: %s", tc.name, got, tc.want, body)
			}
		}
		return code + "\n"
	})
	if err != nil || !strings.Contains(output, "▀") || !strings.Contains(output, `Registered passkey "iPhone" for mac.example.ts.net`) {
		t.Fatalf("add = %q, %v", output, err)
	}
	if keys := passkeyTestKeys(t, file); len(keys) != 1 || keys[0].Host != "mac.example.ts.net" {
		t.Fatalf("keys = %+v", keys)
	}
	if got, body := passkeyTestStatus(t, browser, "GET", link, nil); got != http.StatusNotFound || !strings.Contains(body, "amq-board passkey add --address "+passkeyTestAddress) {
		t.Fatalf("used link HTTP %d: %s", got, body)
	}
	if _, err := os.Lstat(record); !os.IsNotExist(err) {
		t.Fatalf("the registration record stays: %v", err)
	}
	var out bytes.Buffer
	if code := runPasskey([]string{"status"}, strings.NewReader(""), &out); code != 0 || !strings.Contains(out.String(), "Passkey for mac.example.ts.net: ready (iPhone)") || !strings.Contains(out.String(), "Passkey for localhost: unregistered") {
		t.Fatalf("status = %d %q", code, out.String())
	}
	output, err = passkeyCeremony(t, file, "laptop", func(code string) string { return code + "\n" })
	if err != nil || !strings.HasSuffix(output, "run: amq-board passkey add --address "+passkeyTestAddress+"\n") {
		t.Fatalf("add on localhost = %q, %v", output, err)
	}
}

func TestPasskeyAddressRefusalsNameAWorkingCommand(t *testing.T) {
	passkeyTestFile(t)
	const serve = "amq-board serve --port PORT --proxy-origin " + passkeyTestAddress
	step, port := regexp.MustCompile(`run '([^']+)'`), regexp.MustCompile(`--port \d+`)
	check := func(raw, want string) {
		t.Helper()
		address, err := passkeyAddress(raw)
		if err == nil || address != "" {
			t.Fatalf("--address %s was accepted as %q", raw, address)
		}
		if match := step.FindStringSubmatch(err.Error()); match == nil || port.ReplaceAllString(match[1], "--port PORT") != want {
			t.Errorf("--address %s: %v; want the step %q", raw, err, want)
		}
	}
	check(passkeyTestAddress, serve)
	check("http://mac.example.ts.net", serve)
	check("https://127.0.0.1:8765", "amq-board passkey add")
	passkeyTestBoard(t, passkeyTestAddress)
	for _, raw := range []string{"https://other.example.ts.net", "https://mac.example.ts.net:8443", "http://mac.example.ts.net", passkeyTestAddress + "/"} {
		check(raw, "amq-board passkey add --address "+passkeyTestAddress)
	}
	for raw, want := range map[string]string{passkeyTestAddress: passkeyTestAddress, "https://Mac.example.ts.net:443": passkeyTestAddress, "http://localhost:8765": "", "": ""} {
		if got, err := passkeyAddress(raw); err != nil || got != want {
			t.Errorf("--address %q = %q, %v; want %q", raw, got, err, want)
		}
	}
}

// CoreImage, an independent reader, read these codes back when the digests
// were recorded: one block, two blocks, and version 10 with its long length
// field and uneven blocks.
func TestQRCodeKeepsTheReadableForm(t *testing.T) {
	for length, want := range map[int]string{17: "5e05bac85a9d166a", 90: "44eb8c62028ee205", 240: "dfd96e5845e5ea5b"} {
		code, err := qrText(strings.Repeat("https://mac.example.ts.net/passkey/0123456789abcdef", 6)[:length])
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(code))
		if got := hex.EncodeToString(sum[:8]); got != want {
			t.Errorf("%d bytes = %s, want %s", length, got, want)
		}
	}
	if _, err := qrText(fmt.Sprintf("%400d", 1)); err == nil {
		t.Error("a text over the largest code was accepted")
	}
}
