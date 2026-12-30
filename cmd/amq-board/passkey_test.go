package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/passkey"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/creack/pty"
)

const passkeyTestHost = "localhost:43777"

func clearPasskeyOwnerEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{sessionguard.ClaudeSessionEnv, sessionguard.ClaudeHostSessionEnv, sessionguard.ClaudeEnv,
		sessionguard.ClaudeChildSessionEnv, sessionguard.AIAgentEnv, sessionguard.CodexThreadEnv, sessionguard.PiSessionEnv, sessionguard.ManagedSessionEnv} {
		t.Setenv(key, "")
	}
	for _, key := range []string{sessionpin.EnvMe, sessionpin.EnvRoot, sessionpin.EnvRootID, sessionpin.EnvBaseRoot, sessionpin.EnvBaseRootID} {
		t.Setenv(key, "")
		_ = os.Unsetenv(key)
	}
}

func passkeyTestTerminal(t *testing.T, input string) (master, slave *os.File) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("pseudo-terminal is unavailable on Windows")
	}
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(master, input); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	return master, slave
}

// passkeyTestFile points the account's key file at a private home.
func passkeyTestFile(t *testing.T) passkey.File {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	file, err := passkey.OwnerFile()
	if err != nil {
		t.Fatal(err)
	}
	if file.Path() != filepath.Join(home, ".amq", "passkeys.json") {
		t.Fatalf("the key file is not in the private home: %s", file.Path())
	}
	return file
}

func passkeyTestKeys(t *testing.T, file passkey.File) []passkey.Registered {
	t.Helper()
	keys, err := file.Keys()
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func passkeyTestRegistrationSeed(t *testing.T, name string, challenge []byte, origin string) (clientData, attestation []byte, priv ed25519.PrivateKey) {
	t.Helper()
	seed := sha256.Sum256([]byte(name))
	priv = ed25519.NewKeyFromSeed(seed[:])
	clientData = []byte(`{"type":"webauthn.create","challenge":"` + base64.RawURLEncoding.EncodeToString(challenge) + `","origin":"` + origin + `","crossOrigin":false}`)
	rp := sha256.Sum256([]byte(addressHost(origin)))
	auth := append(rp[:], 0x01|0x04|0x40)
	auth = binary.BigEndian.AppendUint32(auth, 0)
	auth = append(auth, make([]byte, 16)...)
	auth = binary.BigEndian.AppendUint16(auth, 1)
	auth = append(auth, 'k')
	cose := []byte{0xa4, 0x01, 0x01, 0x03, 0x27, 0x20, 0x06, 0x21, 0x58, 0x20}
	auth = append(auth, append(cose, priv.Public().(ed25519.PublicKey)...)...)
	attestation = []byte{0xa3, 0x63, 'f', 'm', 't', 0x64, 'n', 'o', 'n', 'e', 0x67, 'a', 't', 't', 'S', 't', 'm', 't', 0xa0,
		0x68, 'a', 'u', 't', 'h', 'D', 'a', 't', 'a', 0x59}
	attestation = binary.BigEndian.AppendUint16(attestation, uint16(len(auth)))
	return clientData, append(attestation, auth...), priv
}

func passkeyTestAssertion(priv ed25519.PrivateKey, challenge []byte, origin string) (clientData, authData, signature []byte) {
	clientData = []byte(`{"type":"webauthn.get","challenge":"` + base64.RawURLEncoding.EncodeToString(challenge) + `","origin":"` + origin + `","crossOrigin":false}`)
	rp := sha256.Sum256([]byte("localhost"))
	authData = binary.BigEndian.AppendUint32(append(rp[:], 0x01|0x04), 0)
	clientSum := sha256.Sum256(clientData)
	signature = ed25519.Sign(priv, append(append([]byte{}, authData...), clientSum[:]...))
	return clientData, authData, signature
}

func passkeyTestPage(challenge []byte) *passkeyPage {
	return &passkeyPage{name: "laptop", host: passkeyTestHost, token: "token", nonce: "nonce", challenge: challenge, userID: []byte("user"),
		deadline: time.Now().Add(time.Minute), now: time.Now, created: make(chan struct{})}
}

func passkeyTestBody(clientData, attestation []byte) string {
	raw, _ := json.Marshal(map[string][]byte{"client_data_json": clientData, "attestation_object": attestation})
	return string(raw)
}

func passkeyPageRequest(p *passkeyPage, method, path, origin, host string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://"+passkeyTestHost+path, body)
	req.Host = host
	req.Header.Set("Origin", origin)
	response := httptest.NewRecorder()
	p.ServeHTTP(response, req)
	return response
}

// Review finding: discouraged non-discoverable registration made the new key invisible to an empty allow list.
func TestPasskeyRegistrationPrefersDiscoverableKeys(t *testing.T) {
	page := passkeyTestPage(make([]byte, 32)).html()
	if !strings.Contains(page, `residentKey: "preferred"`) || strings.Contains(page, `residentKey: "discouraged"`) {
		t.Fatal("registration does not prefer a discoverable passkey")
	}
}

// passkeyCeremony runs passkey add against its real page. The browser part
// creates a key; type gives the terminal line from the code of the page.
func passkeyCeremony(t *testing.T, file passkey.File, name string, typed func(code string) string) (string, error) {
	t.Helper()
	return passkeyCeremonyAt(t, file, name, "", http.DefaultClient, typed)
}

func passkeyCeremonyAt(t *testing.T, file passkey.File, name, address string, browser *http.Client, typed func(code string) string) (string, error) {
	t.Helper()
	before := len(passkeyTestKeys(t, file))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	terminal, keyboard := io.Pipe()
	screen, output := io.Pipe()
	defer func() { _ = keyboard.Close(); _ = screen.Close() }()
	result := make(chan error, 1)
	go func() {
		err := addPasskey(ctx, file, name, address, terminal, output)
		_ = output.Close()
		result <- err
	}()
	lines := bufio.NewReader(screen)
	first, err := lines.ReadString('\n')
	if err != nil {
		t.Fatal(<-result)
	}
	link := strings.Fields(first)[1]
	response, err := browser.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	page, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`const config = (\{.*\});`).FindSubmatch(page)
	var config struct{ Challenge []byte }
	if match == nil || json.Unmarshal(match[1], &config) != nil || len(config.Challenge) != 32 {
		t.Fatalf("the page has no challenge: %s", page)
	}
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	origin := parsed.Scheme + "://" + parsed.Host
	clientData, attestation, _ := passkeyTestRegistrationSeed(t, name, config.Challenge, origin)
	req, err := http.NewRequest(http.MethodPost, link, strings.NewReader(passkeyTestBody(clientData, attestation)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", origin)
	response, err = browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var reply struct{ Code string }
	err = json.NewDecoder(response.Body).Decode(&reply)
	_ = response.Body.Close()
	if err != nil || !regexp.MustCompile(`^\d{6}$`).MatchString(reply.Code) {
		t.Fatalf("page answer %q, %v", reply.Code, err)
	}
	if keys := passkeyTestKeys(t, file); len(keys) != before {
		t.Fatalf("the key was stored before the terminal code: %+v", keys)
	}
	go func() { _, _ = io.WriteString(keyboard, typed(reply.Code)); _ = keyboard.Close() }()
	rest, _ := io.ReadAll(lines)
	if strings.Contains(string(rest), reply.Code) {
		t.Fatalf("the terminal shows the code of the page: %q", rest)
	}
	return string(rest), <-result
}

func TestPasskeyAddListStatusRemove(t *testing.T) {
	clearPasskeyOwnerEnv(t)
	file := passkeyTestFile(t)
	var out bytes.Buffer
	if err := passkeyStatus(file, nil, false, true, &out); err != nil || !strings.Contains(out.String(), "amq-board passkey add") || !strings.Contains(out.String(), "register once again") {
		t.Fatalf("status without a key = %q, %v", out.String(), err)
	}
	// Review finding of e4lw.2: a space inside the typed code does not count.
	output, err := passkeyCeremony(t, file, "laptop", func(code string) string { return "\n" + code[:3] + " " + code[3:] + "\n" })
	if err != nil || !strings.Contains(output, `Registered passkey "laptop" for localhost`) {
		t.Fatalf("add = %q, %v", output, err)
	}
	keys := passkeyTestKeys(t, file)
	if len(keys) != 1 || keys[0].Name != "laptop" || keys[0].Host != "localhost" || freePasskeyName(keys) != "passkey-1" {
		t.Fatalf("keys = %+v", keys)
	}
	out.Reset()
	if code := runPasskey([]string{"list"}, strings.NewReader(""), &out); code != 0 || !strings.Contains(out.String(), "laptop  host=localhost  fingerprint="+keys[0].ShortFingerprint()) {
		t.Fatalf("list = %d %q", code, out.String())
	}
	out.Reset()
	if code := runPasskey([]string{"status", "--json"}, strings.NewReader(""), &out); code != 0 || strings.TrimSpace(out.String()) != `{"state":"ready","hosts":[{"host":"localhost","state":"ready","keys":["laptop"]}]}` {
		t.Fatalf("status = %d %q", code, out.String())
	}
	if err := addPasskey(t.Context(), file, "LAPTOP", "", strings.NewReader(""), io.Discard); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("a used name was accepted: %v", err)
	}
	if err := passkeyCommand(t.Context(), []string{"remove", "laptop"}, strings.NewReader(""), io.Discard); err == nil || !strings.Contains(err.Error(), "owner terminal") {
		t.Fatalf("remove without a terminal: %v", err)
	}
	_, slave := passkeyTestTerminal(t, "")
	if err := passkeyCommand(t.Context(), []string{"remove", "laptop"}, slave, slave); err != nil {
		t.Fatal(err)
	}
	if keys := passkeyTestKeys(t, file); len(keys) != 0 {
		t.Fatalf("keys after remove = %+v", keys)
	}
}

// Review finding: removing a login passkey must warn that existing pages keep their token until a cold start.
func TestPasskeyRemoveProxyKeyWarnsAboutOpenPages(t *testing.T) {
	clearPasskeyOwnerEnv(t)
	file := passkeyTestFile(t)
	challenge := bytes.Repeat([]byte{1}, 32)
	clientData, attestation, _ := passkeyTestRegistrationSeed(t, "phone", challenge, "https://board.example.test")
	key, err := passkey.VerifyRegistration(challenge, "board.example.test", "https://board.example.test", clientData, attestation)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Add(passkey.Register("phone", key, time.Now())); err != nil {
		t.Fatal(err)
	}
	master, slave := passkeyTestTerminal(t, "")
	output := make(chan []byte, 1)
	go func() {
		raw, _ := io.ReadAll(master)
		output <- raw
	}()
	err = passkeyCommand(t.Context(), []string{"remove", "phone"}, slave, slave)
	_ = slave.Close()
	if err != nil {
		t.Fatal(err)
	}
	select {
	case raw := <-output:
		if !strings.Contains(string(raw), "Pages already open keep working until a cold start of the board. Run 'amq-board service restart'.") {
			t.Fatalf("remove output = %q", raw)
		}
	case <-time.After(time.Second):
		t.Fatal("remove output was not read")
	}
}

// Review finding of e4lw.2: status --json printed nothing for a damaged file.
func TestPasskeyStatusJSONNamesADamagedFile(t *testing.T) {
	file := passkeyTestFile(t)
	if err := os.Mkdir(filepath.Dir(file.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file.Path(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	code := runPasskey([]string{"status", "--json"}, strings.NewReader(""), &out)
	var status passkey.Status
	if err := json.Unmarshal(out.Bytes(), &status); err != nil || code != 1 || status.State != "unavailable" || !strings.Contains(status.Detail, file.Path()) {
		t.Fatalf("status = %d %q, %v", code, out.String(), err)
	}
}

// Review finding on the passkey design: a leaked link must not register the
// key of another browser, so one wrong code or a closed terminal ends the
// ceremony.
func TestPasskeyAddStoresNothingWithoutTheCode(t *testing.T) {
	for name, typed := range map[string]func(string) string{
		"wrong code": func(code string) string {
			if code == "000000" {
				return "000001\n"
			}
			return "000000\n" + code + "\n"
		},
		"closed terminal": func(string) string { return "" },
	} {
		t.Run(name, func(t *testing.T) {
			file := passkeyTestFile(t)
			if output, err := passkeyCeremony(t, file, "laptop", typed); err == nil || !strings.Contains(err.Error(), "nothing was stored") {
				t.Fatalf("add = %q, %v", output, err)
			}
			if keys := passkeyTestKeys(t, file); len(keys) != 0 {
				t.Fatalf("stored %+v", keys)
			}
		})
	}
}

// Review finding on the passkey design: only a valid key uses the link, the
// first one stays, and no later request sees its code.
func TestPasskeyPageKeepsTheFirstValidKey(t *testing.T) {
	const origin = "http://" + passkeyTestHost
	challenge := bytes.Repeat([]byte{1}, 32)
	p := passkeyTestPage(challenge)
	clientData, attestation, _ := passkeyTestRegistrationSeed(t, "first", challenge, origin)
	first := passkeyTestBody(clientData, attestation)
	post := func(origin, host, body string) *httptest.ResponseRecorder {
		return passkeyPageRequest(p, http.MethodPost, "/token/", origin, host, strings.NewReader(body))
	}
	if response := passkeyPageRequest(p, http.MethodGet, "/token/", "", "127.0.0.1:43777", nil); response.Code != http.StatusFound || response.Header().Get("Location") != origin+"/token/" {
		t.Fatalf("127.0.0.1 page HTTP %d Location %q", response.Code, response.Header().Get("Location"))
	}
	if response := passkeyPageRequest(p, http.MethodGet, "/token/", "", passkeyTestHost, nil); response.Code != http.StatusOK {
		t.Fatalf("page HTTP %d", response.Code)
	}
	for name, response := range map[string]*httptest.ResponseRecorder{
		"wrong origin": post("http://attacker.test", passkeyTestHost, first),
		"wrong host":   post(origin, "attacker.test", first),
		"invalid key":  post(origin, passkeyTestHost, passkeyTestBody(clientData, attestation[:20])),
	} {
		if response.Code != http.StatusForbidden {
			t.Fatalf("%s HTTP %d: %s", name, response.Code, response.Body.String())
		}
	}
	if response := post(origin, passkeyTestHost, first); response.Code != http.StatusOK {
		t.Fatalf("first key HTTP %d: %s", response.Code, response.Body.String())
	}
	key, code := p.result()
	clientData, attestation, _ = passkeyTestRegistrationSeed(t, "second", challenge, origin)
	if response := post(origin, passkeyTestHost, passkeyTestBody(clientData, attestation)); response.Code != http.StatusConflict || strings.Contains(response.Body.String(), code) {
		t.Fatalf("second key HTTP %d: %s", response.Code, response.Body.String())
	}
	if response := passkeyPageRequest(p, http.MethodGet, "/token/", "", passkeyTestHost, nil); response.Code != http.StatusGone || strings.Contains(response.Body.String(), code) {
		t.Fatalf("used page HTTP %d", response.Code)
	}
	if after, _ := p.result(); after.SPKI != key.SPKI {
		t.Fatal("a second page replaced the first key")
	}
}

func TestPasskeyAgentSessionCannotWrite(t *testing.T) {
	passkeyTestFile(t)
	clearPasskeyOwnerEnv(t)
	t.Setenv(sessionguard.ClaudeSessionEnv, "agent-session")
	for _, args := range [][]string{{"add"}, {"remove", "laptop"}} {
		if err := passkeyCommand(t.Context(), args, strings.NewReader(""), io.Discard); err == nil || !strings.Contains(err.Error(), "outside an agent session") {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

func TestPasskeyPageRefusesIPv6Takeover(t *testing.T) {
	attacker, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 unavailable: %v", err)
	}
	defer func() { _ = attacker.Close() }()
	port := attacker.Addr().(*net.TCPAddr).Port
	if listener, err := listenLocalhostIPv6(fmt.Sprintf("127.0.0.1:%d", port)); err == nil || listener != nil {
		t.Fatalf("a foreign IPv6 listener was taken for a computer without IPv6: %v", err)
	}
}

func passkeyStalledRequest(t *testing.T, readTimeout time.Duration) (*http.Server, net.Conn, *passkeyPage) {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := passkeyTestPage(bytes.Repeat([]byte{1}, 32))
	p.host = listener.Addr().String()
	srv := newPasskeyHTTPServer(p)
	if srv.ReadTimeout != 5*time.Second {
		t.Fatalf("passkey page read timeout = %v", srv.ReadTimeout)
	}
	srv.ReadTimeout = readTimeout
	active := make(chan struct{}, 1)
	srv.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateActive {
			select {
			case active <- struct{}{}:
			default:
			}
		}
	}
	go func() { _ = srv.Serve(listener) }()
	conn, err := net.Dial("tcp4", p.host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(); _ = srv.Close(); _ = listener.Close() })
	if _, err := fmt.Fprintf(conn, "POST /token/ HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nContent-Length: 1024\r\nConnection: close\r\n\r\n{", p.host, p.origin()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-active:
	case <-time.After(time.Second):
		t.Fatal("stalled request did not become active")
	}
	return srv, conn, p
}

func TestPasskeyPageBodyReadTimesOut(t *testing.T) {
	_, conn, p := passkeyStalledRequest(t, 50*time.Millisecond)
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, conn); err != nil {
		t.Fatal(err)
	}
	if _, code := p.result(); code != "" {
		t.Fatal("a stalled body used the link")
	}
}

func TestPasskeyPageShutdownForceClosesStalledRequest(t *testing.T) {
	srv, conn, _ := passkeyStalledRequest(t, time.Minute)
	shutdownPasskeyHTTPServer(srv, 50*time.Millisecond)
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, conn); err != nil {
		t.Fatal(err)
	}
}

type passkeyExpiringBody struct {
	body    *strings.Reader
	advance func()
}

func (r *passkeyExpiringBody) Read(buffer []byte) (int, error) {
	r.advance()
	return r.body.Read(buffer)
}

func TestPasskeyPageRechecksExpiryAfterBodyRead(t *testing.T) {
	const origin = "http://" + passkeyTestHost
	start := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	now := start.Add(119 * time.Second)
	challenge := bytes.Repeat([]byte{1}, 32)
	clientData, attestation, _ := passkeyTestRegistrationSeed(t, "late", challenge, origin)
	p := passkeyTestPage(challenge)
	p.deadline, p.now = start.Add(2*time.Minute), func() time.Time { return now }
	response := passkeyPageRequest(p, http.MethodPost, "/token/", origin, passkeyTestHost,
		&passkeyExpiringBody{body: strings.NewReader(passkeyTestBody(clientData, attestation)), advance: func() { now = start.Add(120 * time.Second) }})
	if _, code := p.result(); response.Code != http.StatusForbidden || code != "" {
		t.Fatalf("expired body = HTTP %d body=%q", response.Code, response.Body.String())
	}
}
