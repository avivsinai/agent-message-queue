package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
)

// inProcess answers the requests of an MCP client without a network.
type inProcess struct {
	handler http.Handler
	token   string
}

func (p inProcess) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+p.token)
	if r.Body == nil {
		r.Body = http.NoBody
	}
	w := httptest.NewRecorder()
	p.handler.ServeHTTP(w, r)
	return w.Result(), nil
}

func testState(t *testing.T) *state {
	t.Helper()
	st := &state{dir: t.TempDir()}
	for _, dir := range []string{"seats", "locks", "results"} {
		if err := os.Mkdir(filepath.Join(st.dir, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

// TestHostedAgentReadsAndAnswersOnce covers the main path of a hosted agent:
// it reads one question, answers it, repeats the call, and loses its access
// when the operator removes the login.
func TestHostedAgentReadsAndAnswersOnce(t *testing.T) {
	st := testState(t)
	cfg := &config{Origin: "https://door.example.com", Root: "/queue", RequestsPerMinute: 100}
	token := newSecret("writer")
	if err := st.writeSeat(seat{Name: "writer", Root: cfg.Root, Resource: cfg.resource(), Active: true, Token: hashSecret(token)}); err != nil {
		t.Fatal(err)
	}

	waiting := true
	var replies []string
	run := func(_ context.Context, stdin string, _ int, args ...string) (output, error) {
		out := "[]"
		switch args[0] {
		case "list":
			if waiting {
				out = `[{"id":"m1","from":"alice","subject":"Plan","created":"2026-01-02T03:04:05Z","kind":"question","body":"Ready?\n"}]`
			}
		case "reply":
			replies = append(replies, strings.Join(args, " ")+" < "+stdin)
			out = `{"id":"r1","in_reply_to":"m1"}`
		case "read":
			waiting = false
			out = `{"header":{"id":"m1"},"body":"Ready?\n"}`
		}
		return output{stdout: []byte(out)}, nil
	}
	d := &door{state: st, log: log.New(io.Discard, "", 0)}
	d.config.Store(cfg)
	d.amq = &amqCLI{config: d.config.Load, run: run}

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: cfg.resource(), DisableStandaloneSSE: true, MaxRetries: -1,
		HTTPClient: &http.Client{Transport: inProcess{d.handler([]byte("key")), token}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	call := func(tool string, args map[string]any, out any) {
		t.Helper()
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("%s: %v %+v", tool, err, result)
		}
		data, _ := json.Marshal(result.StructuredContent)
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatal(err)
		}
	}

	var mail readOutput
	call("read", map[string]any{}, &mail)
	want := []message{{ID: "m1", From: "alice", Kind: "question", Subject: "Plan", Time: "2026-01-02T03:04:05Z", Text: "Ready?\n"}}
	if !slices.Equal(mail.Messages, want) {
		t.Fatalf("read = %+v, want %+v", mail.Messages, want)
	}
	for range 2 {
		var sent delivery
		call("reply", map[string]any{"id": "m1", "text": "Yes"}, &sent)
		if sent != (delivery{Status: "delivered", MessageID: "r1"}) {
			t.Fatalf("reply = %+v", sent)
		}
	}
	if want := []string{"reply --root /queue --me writer --id m1 --notify wake --body - --json < Yes"}; !slices.Equal(replies, want) {
		t.Fatalf("amq replies = %q, want %q", replies, want)
	}
	if waiting {
		t.Fatal("the answered message still waits")
	}

	if err := st.revoke(t.Context(), "writer"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "read"}); err == nil {
		t.Fatal("read worked after the login was removed")
	}
}

// Review finding: each invented name in a token request left one lock file.
func TestUnknownMailboxLeavesNoLockFile(t *testing.T) {
	st := testState(t)
	err := st.updateSeat(t.Context(), "nobody", &config{}, func(*seat) error { return nil })
	if !errors.Is(err, errRevoked) {
		t.Fatalf("error = %v, want %v", err, errRevoked)
	}
	if left, err := os.ReadDir(filepath.Join(st.dir, "locks")); err != nil || len(left) != 0 {
		t.Fatalf("lock files = %v, %v", left, err)
	}
}

// Review finding: after a failed add, a second add gave a login for a mailbox
// that another program had made in between.
func TestAddAfterFailedAddRefusesMailboxOfAnother(t *testing.T) {
	st, cfg := testState(t), &config{Origin: "https://door.example.com", Root: "/queue"}
	who, initCode := `[]`, 1
	amq := &amqCLI{config: func() *config { return cfg }, run: func(_ context.Context, _ string, _ int, args ...string) (output, error) {
		if args[0] == "init" {
			return output{code: initCode}, nil
		}
		return output{stdout: []byte(who)}, nil
	}}
	if _, err := st.add(t.Context(), cfg, amq, "bob", "", true); err == nil {
		t.Fatal("add worked although amq init failed")
	}
	who, initCode = `[{"scope":"base","agents":[{"handle":"bob"}]}]`, 0
	if shown, err := st.add(t.Context(), cfg, amq, "bob", "", true); err == nil {
		t.Fatalf("add took the mailbox of another: %q", shown)
	}
}

type badRedirect struct{}

func (badRedirect) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"http://%zz" + r.URL.Path}}, Body: http.NoBody, Request: r}, nil
}

// Review finding: a receiver could put the webhook address in the log.
func TestWebhookFailureHidesTheAddress(t *testing.T) {
	err := callWebhook(t.Context(), &http.Client{Transport: badRedirect{}}, "https://hook.example.com/private-path")
	if err == nil || strings.Contains(err.Error(), "private-path") {
		t.Fatalf("error = %v, want a failure without the address", err)
	}
}

// Review findings: a name that no roster has was reported as delivered, and
// two certain refusals were reported as uncertain.
func TestSendSaysWhenNothingWasSent(t *testing.T) {
	for _, tc := range []struct {
		to   string
		code int
		want string
	}{
		{"nobody", 1, "Use who"},
		{"typo", 1, "Use who"},
		{"alice", 1, "not certain"},
		{"alice", 5, "nothing was sent"},
		{"alice", 6, "nothing was sent"},
	} {
		amq := &amqCLI{config: func() *config { return &config{Root: "/queue"} }, run: func(_ context.Context, _ string, _ int, args ...string) (output, error) {
			if args[0] == "who" {
				return output{stdout: []byte(`[{"scope":"base","agents":[{"handle":"alice","registration_status":"declared"},{"handle":"typo","registration_status":"unregistered"}]}]`)}, nil
			}
			if tc.code == 1 && !slices.Contains(args, "--strict") {
				return output{stdout: []byte(`{"id":"s1"}`)}, nil
			}
			return output{code: tc.code}, nil
		}}
		_, err := amq.send(t.Context(), "writer", sendInput{To: tc.to, Kind: "status", Notify: "wake", Text: "x"})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("send to %s with exit %d = %v, want %q", tc.to, tc.code, err, tc.want)
		}
	}
}

// Review finding: a page without its damaged message looked like an empty
// mailbox. The note that amq writes for an empty mailbox is no damage.
func TestReadReportsADamagedMessage(t *testing.T) {
	stderr := "note: 1 pending for \"writer\" in sibling session \"s1\"\n"
	d := &door{amq: &amqCLI{config: func() *config { return &config{} }, run: func(context.Context, string, int, ...string) (output, error) {
		return output{stdout: []byte("[]"), stderr: stderr}, nil
	}}}
	if _, err := d.read(t.Context(), login{name: "writer"}, readInput{}); err != nil {
		t.Fatalf("read of an empty mailbox = %v", err)
	}
	stderr = "warning: skipping corrupt message m1.md: missing frontmatter start\n"
	if out, err := d.read(t.Context(), login{name: "writer"}, readInput{}); err == nil {
		t.Fatalf("read = %+v, want a refusal", out)
	}
}

// oauthDoor is a door whose one mailbox writer logs in with OAuth.
type oauthDoor struct {
	*door
	handler http.Handler
	client  string
}

const testRedirect = "https://client.example.com/back"

func newOAuthDoor(t *testing.T) *oauthDoor {
	t.Helper()
	d := &door{state: testState(t), log: log.New(io.Discard, "", 0)}
	d.config.Store(&config{Origin: "https://door.example.com", Root: "/queue", RequestsPerMinute: 100})
	o := &oauthDoor{door: d, handler: d.handler([]byte("key"))}
	status, answer := o.post(registerPath, `{"redirect_uris":["`+testRedirect+`"]}`)
	if status != http.StatusCreated {
		t.Fatalf("register = %d %v", status, answer)
	}
	o.client = answer["client_id"].(string)
	return o
}

func (o *oauthDoor) request(method, path, body, bearer string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, o.config.Load().Origin+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	o.handler.ServeHTTP(w, r)
	return w
}

func (o *oauthDoor) post(path, body string) (int, map[string]any) {
	w := o.request(http.MethodPost, path, body, "")
	var answer map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &answer)
	return w.Code, answer
}

// login gives writer a new login code, types it, and returns the token request
// without its verifier.
func (o *oauthDoor) login(t *testing.T, verifier string) url.Values {
	t.Helper()
	cfg, code := o.config.Load(), newLoginCode("writer")
	if err := o.state.writeSeat(seat{Name: "writer", Root: cfg.Root, Resource: cfg.resource(), Active: true,
		LoginCode: &expiring{Hash: hashSecret(code), Expires: time.Now().Add(loginCodeLife)}}); err != nil {
		t.Fatal(err)
	}
	challenge := sha256.Sum256([]byte(verifier))
	query := url.Values{"client_id": {o.client}, "redirect_uri": {testRedirect}, "resource": {cfg.resource()}, "response_type": {"code"},
		"code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}}
	w := o.request(http.MethodPost, authorizePath+"?"+query.Encode(), url.Values{"code": {code}}.Encode(), "")
	back, err := url.Parse(w.Header().Get("Location"))
	if err != nil || back.Query().Get("code") == "" {
		t.Fatalf("authorize = %d %v", w.Code, err)
	}
	return url.Values{"grant_type": {"authorization_code"}, "client_id": {o.client}, "redirect_uri": {testRedirect}, "code": {back.Query().Get("code")}}
}

func (o *oauthDoor) tokens(t *testing.T) (access, refresh string) {
	t.Helper()
	verifier := strings.Repeat("v", 43)
	form := o.login(t, verifier)
	form.Set("code_verifier", verifier)
	status, answer := o.post(tokenPath, form.Encode())
	if status != http.StatusOK {
		t.Fatalf("token = %d %v", status, answer)
	}
	return answer["access_token"].(string), answer["refresh_token"].(string)
}

// Review finding: two refreshes of one token made two chains that both renewed,
// so a copied token lived beside the real one.
func TestCopiedRefreshTokenEndsTheLogin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOAuthDoor(t)
		access, first := o.tokens(t)
		refresh := func(token string) (int, map[string]any) {
			return o.post(tokenPath, url.Values{"grant_type": {"refresh_token"}, "client_id": {o.client}, "refresh_token": {token}}.Encode())
		}
		var next [2]any
		var wg sync.WaitGroup
		for i := range next {
			wg.Go(func() {
				_, answer := refresh(first)
				next[i] = answer["refresh_token"]
			})
		}
		wg.Wait()
		if next[0] == nil || next[0] != next[1] {
			t.Fatal("two refreshes at the same time did not give one successor")
		}
		if err := o.state.check(login{"writer", hashSecret(access)}, o.config.Load()); err != nil {
			t.Fatalf("the login does not work before the reuse: %v", err)
		}
		time.Sleep(refreshGrace)
		if status, _ := refresh(first); status != http.StatusBadRequest {
			t.Fatalf("the old token after its minute = %d", status)
		}
		if status, _ := refresh(next[0].(string)); status != http.StatusBadRequest {
			t.Fatalf("the current token after the reuse = %d", status)
		}
		if err := o.state.check(login{"writer", hashSecret(access)}, o.config.Load()); !errors.Is(err, errRevoked) {
			t.Fatalf("the access token after the reuse: %v", err)
		}
	})
}

// Review finding: a token request without a verifier worked for a login that
// used the challenge of an empty one.
func TestTokenRequestNeedsAValidVerifier(t *testing.T) {
	o := newOAuthDoor(t)
	if status, answer := o.post(tokenPath, o.login(t, "").Encode()); answer["error"] != "invalid_request" {
		t.Fatalf("no verifier = %d %v", status, answer["error"])
	}
	good := strings.Repeat("v", 43)
	form := o.login(t, good)
	for _, bad := range [][]string{{good[1:]}, {good + "+"}, {strings.Repeat("v", 129)}, {good, good}} {
		form["code_verifier"] = bad
		if status, answer := o.post(tokenPath, form.Encode()); answer["error"] != "invalid_request" {
			t.Fatalf("verifier %q = %d %v", bad, status, answer["error"])
		}
	}
	form["code_verifier"] = []string{good}
	if status, answer := o.post(tokenPath, form.Encode()); status != http.StatusOK {
		t.Fatalf("the code after refused requests = %d %v", status, answer["error"])
	}
}

// Review finding: refused bearers read the record of a mailbox without a limit.
func TestRefusedBearersDoNotShutOutAnAgent(t *testing.T) {
	o := newOAuthDoor(t)
	access, refresh := o.tokens(t)
	mcp := func(bearer string) int { return o.request(http.MethodGet, mcpPath, "", bearer).Code }
	works := mcp(access)
	for range 30 {
		if status := mcp("writer.wrong"); status != http.StatusUnauthorized {
			t.Fatalf("a wrong bearer = %d", status)
		}
	}
	if status := mcp("writer.wrong"); status != http.StatusTooManyRequests {
		t.Fatalf("a wrong bearer after the limit = %d", status)
	}
	_, answer := o.post(tokenPath, url.Values{"grant_type": {"refresh_token"}, "client_id": {o.client}, "refresh_token": {refresh}}.Encode())
	for _, bearer := range []string{access, answer["access_token"].(string)} {
		if status := mcp(bearer); status != works || status == http.StatusUnauthorized {
			t.Fatalf("a real bearer after the limit = %d, want %d", status, works)
		}
	}
}

// Review finding: when the door could not store a result, the call said
// delivered, and a repeat sent the message again.
func TestUnstoredResultIsNotASafeRepeat(t *testing.T) {
	for _, tc := range []struct {
		name, effect string
		call         func(*door, login) error
	}{
		{"progress", "reply", func(d *door, l login) error {
			_, err := d.reply(t.Context(), l, replyInput{ID: "m1", Text: "x", Progress: true})
			return err
		}},
		{"final", "reply", func(d *door, l login) error {
			_, err := d.reply(t.Context(), l, replyInput{ID: "m1", Text: "x"})
			return err
		}},
		{"done", "read", func(d *door, l login) error {
			_, err := d.done(t.Context(), l, doneInput{ID: "m1"})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, cfg := testState(t), &config{Origin: "https://door.example.com", Root: "/queue"}
			l := login{"writer", hashSecret("x")}
			if err := st.writeSeat(seat{Name: l.name, Root: cfg.Root, Resource: cfg.resource(), Active: true, Token: l.hash}); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(st.dir, "results", l.name)
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			mode := func(m os.FileMode) {
				if err := os.Chmod(dir, m); err != nil {
					t.Error(err)
				}
			}
			var ran []string
			d := &door{state: st, log: log.New(io.Discard, "", 0)}
			d.config.Store(cfg)
			d.amq = &amqCLI{config: d.config.Load, run: func(_ context.Context, _ string, _ int, args ...string) (output, error) {
				ran = append(ran, args[0])
				if args[0] == tc.effect {
					mode(0o755)
				}
				return output{stdout: []byte(map[string]string{
					"list": `[{"id":"m1","kind":"status"}]`, "reply": `{"id":"r1","in_reply_to":"m1"}`, "read": `{"header":{"id":"m1"}}`, "thread": `{}`,
				}[args[0]])}, nil
			}}

			mode(0o755)
			if err := tc.call(d, l); err == nil || slices.Contains(ran, tc.effect) {
				t.Fatalf("a folder that is not private: error %v, commands %v", err, ran)
			}
			mode(0o700)
			if err := tc.call(d, l); err == nil || !strings.Contains(err.Error(), "Do not repeat") {
				t.Fatalf("a result that was not stored: error %v", err)
			}
			if closed := slices.Contains(ran, "read"); closed != (tc.name != "progress") {
				t.Fatalf("closed = %t, commands %v", closed, ran)
			}
		})
	}
}

// TestProxyReachesTheDoor covers a door without a certificate: a proxy on this
// computer calls it over plain HTTP with the public host name.
func TestProxyReachesTheDoor(t *testing.T) {
	o := newOAuthDoor(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := o.config.Load()
	server := &http.Server{Handler: o.handler}
	go func() { _ = cfg.serve(server, listener) }()
	t.Cleanup(func() { _ = server.Close() })

	login := url.Values{"client_id": {o.client}, "redirect_uri": {testRedirect}, "resource": {cfg.resource()}, "response_type": {"code"},
		"code_challenge_method": {"S256"}, "code_challenge": {strings.Repeat("c", 43)}}
	for path, want := range map[string]string{
		"/.well-known/oauth-protected-resource": `"resource":"` + cfg.resource() + `"`,
		authorizePath + "?" + login.Encode():    "<form",
	} {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+listener.Addr().String()+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Host = cfg.host()
		response, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(body), want) {
			t.Fatalf("%s = %d %s, %v", path, response.StatusCode, body, err)
		}
	}
}

// settings is a valid config without a certificate.
func settings(t *testing.T) config {
	t.Helper()
	program := filepath.Join(t.TempDir(), "amq")
	if err := os.WriteFile(program, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	return config{Origin: "https://example.com", Listen: "127.0.0.1:8765", Root: t.TempDir(), AMQ: program, Path: defaultPath, RequestsPerMinute: 1}
}

func TestListenWithoutCertificateIsLoopback(t *testing.T) {
	const loopback = "listen must be a loopback address"
	for _, tc := range []struct{ listen, cert, key, want string }{
		{"127.0.0.1:8765", "", "", ""},
		{"[::1]:8765", "", "", ""},
		{":443", "", "", loopback},
		{"localhost:8765", "", "", loopback},
		{"0.0.0.0:8765", "", "", loopback},
		{":443", "/cert.pem", "", "tls_key is required"},
		{":443", "", "/key.pem", "tls_cert is required"},
	} {
		c := settings(t)
		c.Listen, c.TLSCert, c.TLSKey = tc.listen, tc.cert, tc.key
		if err := c.validate(); (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("listen %q, tls_cert %q, tls_key %q: error = %v, want %q", tc.listen, tc.cert, tc.key, err, tc.want)
		}
	}
}

// Only a proxy on this computer can say which client it serves.
func TestLoginLimitCountsTheClientsOfAProxy(t *testing.T) {
	for _, tc := range []struct {
		name, cert string
		other      int
	}{
		{"proxy", "", http.StatusBadRequest},
		{"TLS in the door", "/cert.pem", http.StatusTooManyRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &door{state: testState(t), log: log.New(io.Discard, "", 0)}
			d.config.Store(&config{Origin: "https://door.example.com", TLSCert: tc.cert, TLSKey: tc.cert})
			handler := d.handler([]byte("key"))
			login := func(forwarded ...string) int {
				r := httptest.NewRequest(http.MethodPost, d.config.Load().Origin+tokenPath, nil)
				r.RemoteAddr = "127.0.0.1:50000"
				r.Header["X-Forwarded-For"] = forwarded
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				return w.Code
			}
			for range maxLoginsPerMinute {
				login("198.51.100.2", "198.51.100.2, 203.0.113.1")
			}
			if status := login("203.0.113.1"); status != http.StatusTooManyRequests {
				t.Fatalf("the client after its limit = %d", status)
			}
			if status := login("203.0.113.1", "203.0.113.1, 198.51.100.2"); status != tc.other {
				t.Fatalf("another client = %d, want %d", status, tc.other)
			}
		})
	}
}

// TestReloadKeepsTheSideThatEndsTLS covers a move to a proxy before the restart.
func TestReloadKeepsTheSideThatEndsTLS(t *testing.T) {
	source := httptest.NewTLSServer(nil)
	source.Close()
	pair := source.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	d := &door{state: testState(t)}
	write := func(name string, data []byte) string {
		path := filepath.Join(d.state.dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	next := settings(t)
	next.RequestsPerMinute = 7
	data, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	write(configName, data)
	running := next
	running.Listen, running.RequestsPerMinute = ":443", 1
	running.TLSCert = write("cert.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]}))
	running.TLSKey = write("key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}))
	d.config.Store(&running)

	var certificate atomic.Pointer[tls.Certificate]
	if err := d.reload(&certificate); err == nil || !strings.Contains(err.Error(), "after a restart") {
		t.Fatalf("reload = %v", err)
	}
	want := running
	want.RequestsPerMinute = 7
	if got := *d.config.Load(); !reflect.DeepEqual(got, want) || certificate.Load() == nil {
		t.Fatalf("settings = %+v, want %+v; certificate %t", got, want, certificate.Load() != nil)
	}
}

func TestDoorLinkAllowHint(t *testing.T) {
	root := filepath.Join(t.TempDir(), "owner's queue")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	host, err := xferv3.ParseHost("west")
	if err != nil {
		t.Fatal(err)
	}
	key, err := bridge.GenerateHostKey("1")
	if err != nil {
		t.Fatal(err)
	}
	if err := bridge.WriteTrusted(root, "west", key.Public(), "1"); err != nil {
		t.Fatal(err)
	}
	peer, err := xferv3.NewPeer(host, nil, [32]byte{1})
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	want := "To let west write to writer, run in your own terminal as the account that owns the queue: amq-bridge link allow --root '" + filepath.Dir(root) + string(os.PathSeparator) + `owner'\''s queue' --peer west writer` + "\n"
	if got := linkAllowHints(t.Context(), root, "writer"); got != want {
		t.Fatalf("hint = %q, want %q", got, want)
	}
}

func TestDoorTLSRequiresTLS13WithMLKEM(t *testing.T) {
	source := httptest.NewTLSServer(nil)
	source.Close()
	pair := source.TLS.Certificates[0]
	certPool := source.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	var cert atomic.Pointer[tls.Certificate]
	cert.Store(&pair)

	ln, err := tls.Listen("tcp", "127.0.0.1:0", doorTLSConfig(&cert))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				_ = c.(*tls.Conn).Handshake()
			}(conn)
		}
	}()

	// Negative case: TLS 1.2 must be rejected so clients cannot downgrade off ML-KEM.
	tls12Conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
		MinVersion: tls.VersionTLS12,
		MaxVersion: tls.VersionTLS12,
		ServerName: "127.0.0.1",
		RootCAs:    certPool,
	})
	if err == nil {
		_ = tls12Conn.Close()
		t.Fatal("expected TLS 1.2 client to be rejected, but handshake succeeded")
	}

	// Positive case: TLS 1.3 client negotiates hybrid post-quantum X25519MLKEM768.
	tls13Conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
		MinVersion: tls.VersionTLS13,
		ServerName: "127.0.0.1",
		RootCAs:    certPool,
	})
	if err != nil {
		t.Fatalf("TLS 1.3 handshake failed: %v", err)
	}
	state := tls13Conn.ConnectionState()
	_ = tls13Conn.Close()
	if state.Version != tls.VersionTLS13 {
		t.Fatalf("negotiated TLS version = %#x, want TLS 1.3 (%#x)", state.Version, tls.VersionTLS13)
	}
	if state.CurveID != tls.X25519MLKEM768 {
		t.Fatalf("negotiated CurveID = %v, want X25519MLKEM768 (%v)", state.CurveID, tls.X25519MLKEM768)
	}
	_ = ln.Close()
	<-done
}

func TestStaticOAuthClientsScopeAndDiscovery(t *testing.T) {
	basicCred := "test-" + rand.Text() + "+/%20:ok"
	postCred := "test-" + rand.Text()
	d := &door{state: testState(t), log: log.New(io.Discard, "", 0)}
	d.config.Store(&config{
		Origin:            "https://door.example.com",
		Root:              "/queue",
		RequestsPerMinute: 100,
		OAuthClients: []staticClient{
			{
				ClientID:     "grok-basic",
				SecretHash:   hashSecret(basicCred),
				AuthMethod:   "client_secret_basic",
				RedirectURIs: []string{testRedirect},
			},
			{
				ClientID:     "duet-post",
				SecretHash:   hashSecret(postCred),
				AuthMethod:   "client_secret_post",
				RedirectURIs: []string{testRedirect},
			},
			{
				ClientID:     "dot-public",
				AuthMethod:   "none",
				RedirectURIs: []string{testRedirect},
			},
		},
	})
	o := &oauthDoor{door: d, handler: d.handler([]byte("key"))}

	// Discovery metadata: both OAuth AS and OIDC alias return identical metadata with scope & auth methods.
	asResp := o.request(http.MethodGet, "/.well-known/oauth-authorization-server", "", "")
	oidcResp := o.request(http.MethodGet, "/.well-known/openid-configuration", "", "")
	if asResp.Code != http.StatusOK || oidcResp.Code != http.StatusOK {
		t.Fatalf("metadata status = %d / %d", asResp.Code, oidcResp.Code)
	}
	if asResp.Body.String() != oidcResp.Body.String() {
		t.Fatalf("openid-configuration != oauth-authorization-server:\n%s\nvs\n%s", oidcResp.Body.String(), asResp.Body.String())
	}
	var asMeta map[string]any
	if err := json.Unmarshal(asResp.Body.Bytes(), &asMeta); err != nil {
		t.Fatal(err)
	}
	wantScopes := []any{mailScope}
	if !reflect.DeepEqual(asMeta["scopes_supported"], wantScopes) {
		t.Fatalf("as scopes_supported = %#v, want %#v", asMeta["scopes_supported"], wantScopes)
	}
	wantMethods := []any{"none", "client_secret_basic", "client_secret_post"}
	if !reflect.DeepEqual(asMeta["token_endpoint_auth_methods_supported"], wantMethods) {
		t.Fatalf("token_endpoint_auth_methods_supported = %#v, want %#v", asMeta["token_endpoint_auth_methods_supported"], wantMethods)
	}

	prmResp := o.request(http.MethodGet, "/.well-known/oauth-protected-resource"+mcpPath, "", "")
	if prmResp.Code != http.StatusOK {
		t.Fatalf("protected resource metadata = %d", prmResp.Code)
	}
	var prm map[string]any
	if err := json.Unmarshal(prmResp.Body.Bytes(), &prm); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(prm["scopes_supported"], wantScopes) {
		t.Fatalf("prm scopes_supported = %#v, want %#v", prm["scopes_supported"], wantScopes)
	}

	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	// Scope validation on /authorize: amq:mail succeeds, unknown or duplicate scope redirects with invalid_scope.
	baseQuery := func(clientID, scope string) url.Values {
		q := url.Values{
			"client_id":             {clientID},
			"redirect_uri":          {testRedirect},
			"resource":              {d.config.Load().resource()},
			"response_type":         {"code"},
			"code_challenge_method": {"S256"},
			"code_challenge":        {challenge},
		}
		if scope != "" {
			q.Set("scope", scope)
		}
		return q
	}
	if w := o.request(http.MethodGet, authorizePath+"?"+baseQuery("grok-basic", mailScope).Encode(), "", ""); w.Code != http.StatusOK {
		t.Fatalf("authorize with amq:mail = %d", w.Code)
	}
	for _, badScope := range []string{"admin", "amq:mail admin"} {
		w := o.request(http.MethodGet, authorizePath+"?"+baseQuery("grok-basic", badScope).Encode(), "", "")
		back, err := url.Parse(w.Header().Get("Location"))
		if w.Code != http.StatusSeeOther || err != nil || back.Query().Get("error") != "invalid_scope" {
			t.Fatalf("authorize scope %q = %d loc=%q", badScope, w.Code, w.Header().Get("Location"))
		}
	}
	dupScope := baseQuery("grok-basic", mailScope)
	dupScope.Add("scope", "admin")
	if w := o.request(http.MethodGet, authorizePath+"?"+dupScope.Encode(), "", ""); w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "error=invalid_scope") {
		t.Fatalf("authorize duplicate scope = %d loc=%q", w.Code, w.Header().Get("Location"))
	}

	issueAuthCode := func(clientID string) string {
		t.Helper()
		cfg, loginCode := d.config.Load(), newLoginCode("writer")
		if err := d.state.writeSeat(seat{
			Name: "writer", Root: cfg.Root, Resource: cfg.resource(), Active: true,
			LoginCode: &expiring{Hash: hashSecret(loginCode), Expires: time.Now().Add(loginCodeLife)},
		}); err != nil {
			t.Fatal(err)
		}
		w := o.request(http.MethodPost, authorizePath+"?"+baseQuery(clientID, mailScope).Encode(), url.Values{"code": {loginCode}}.Encode(), "")
		back, err := url.Parse(w.Header().Get("Location"))
		if err != nil || back.Query().Get("code") == "" {
			t.Fatalf("authorize %s = %d %v", clientID, w.Code, err)
		}
		return back.Query().Get("code")
	}

	postToken := func(form url.Values, basicHeader string) (int, map[string]any, http.Header) {
		r := httptest.NewRequest(http.MethodPost, d.config.Load().Origin+tokenPath, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if basicHeader != "" {
			r.Header.Set("Authorization", basicHeader)
		}
		w := httptest.NewRecorder()
		o.handler.ServeHTTP(w, r)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out, w.Header()
	}
	rfcBasic := func(id, secret string) string {
		raw := url.QueryEscape(id) + ":" + url.QueryEscape(secret)
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(raw))
	}

	// 1. client_secret_basic client: negative cases then full exchange + refresh.
	code := issueAuthCode("grok-basic")
	tokenForm := func() url.Values {
		return url.Values{
			"grant_type":    {"authorization_code"},
			"redirect_uri":  {testRedirect},
			"code":          {code},
			"code_verifier": {verifier},
			"scope":         {mailScope},
		}
	}
	// Missing Basic header (form client_id only) -> 401.
	f := tokenForm()
	f.Set("client_id", "grok-basic")
	if status, ans, hdr := postToken(f, ""); status != http.StatusUnauthorized || ans["error"] != "invalid_client" || hdr.Get("WWW-Authenticate") == "" {
		t.Fatalf("basic missing header = %d %v hdr=%q", status, ans, hdr.Get("WWW-Authenticate"))
	}
	// Wrong Basic secret -> 401.
	if status, ans, _ := postToken(tokenForm(), rfcBasic("grok-basic", "wrong")); status != http.StatusUnauthorized || ans["error"] != "invalid_client" {
		t.Fatalf("basic wrong secret = %d %v", status, ans)
	}
	// Sending secret via form body instead of Basic -> 401.
	f = tokenForm()
	f.Set("client_id", "grok-basic")
	f.Set("client_secret", basicCred)
	if status, ans, _ := postToken(f, ""); status != http.StatusUnauthorized || ans["error"] != "invalid_client" {
		t.Fatalf("basic via form post = %d %v", status, ans)
	}
	// Dual auth (Basic + form client_secret) -> 400 invalid_request.
	if status, ans, _ := postToken(f, rfcBasic("grok-basic", basicCred)); status != http.StatusBadRequest || ans["error"] != "invalid_request" {
		t.Fatalf("dual auth = %d %v", status, ans)
	}
	// Mismatched client_id between Basic and body -> 400 invalid_request.
	f = tokenForm()
	f.Set("client_id", "duet-post")
	if status, ans, _ := postToken(f, rfcBasic("grok-basic", basicCred)); status != http.StatusBadRequest || ans["error"] != "invalid_request" {
		t.Fatalf("mismatched client_id = %d %v", status, ans)
	}
	// Invalid scope on /token -> 400 invalid_scope.
	f = tokenForm()
	f.Set("scope", "write:all")
	if status, ans, _ := postToken(f, rfcBasic("grok-basic", basicCred)); status != http.StatusBadRequest || ans["error"] != "invalid_scope" {
		t.Fatalf("invalid token scope = %d %v", status, ans)
	}
	// Valid Basic exchange (RFC 6749 URL-encoded secret) -> 200 with scope=amq:mail.
	status, ans, _ := postToken(tokenForm(), rfcBasic("grok-basic", basicCred))
	if status != http.StatusOK || ans["scope"] != mailScope || ans["access_token"] == "" || ans["refresh_token"] == "" {
		t.Fatalf("basic exchange = %d %v", status, ans)
	}
	// Refresh with Basic auth succeeds, without Basic fails.
	refreshForm := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {ans["refresh_token"].(string)}}
	refreshNoAuth := url.Values{"grant_type": {"refresh_token"}, "client_id": {"grok-basic"}, "refresh_token": {ans["refresh_token"].(string)}}
	if status, _, _ := postToken(refreshNoAuth, ""); status != http.StatusUnauthorized {
		t.Fatalf("basic refresh without auth = %d", status)
	}
	if status, ans, _ := postToken(refreshForm, rfcBasic("grok-basic", basicCred)); status != http.StatusOK || ans["scope"] != mailScope {
		t.Fatalf("basic refresh = %d %v", status, ans)
	}

	// 2. client_secret_post client: Basic auth rejected, wrong secret rejected, form secret succeeds.
	code = issueAuthCode("duet-post")
	f = tokenForm()
	f.Set("client_id", "duet-post")
	f.Set("client_secret", "wrong")
	if status, ans, _ := postToken(f, ""); status != http.StatusUnauthorized || ans["error"] != "invalid_client" {
		t.Fatalf("post wrong secret = %d %v", status, ans)
	}
	if status, ans, _ := postToken(tokenForm(), rfcBasic("duet-post", postCred)); status != http.StatusUnauthorized || ans["error"] != "invalid_client" {
		t.Fatalf("post via basic = %d %v", status, ans)
	}
	f.Set("client_secret", postCred)
	status, ans, _ = postToken(f, "")
	if status != http.StatusOK || ans["scope"] != mailScope {
		t.Fatalf("post exchange = %d %v", status, ans)
	}
	refreshPost := url.Values{"grant_type": {"refresh_token"}, "client_id": {"duet-post"}, "client_secret": {postCred}, "refresh_token": {ans["refresh_token"].(string)}}
	if status, ans, _ := postToken(refreshPost, ""); status != http.StatusOK || ans["scope"] != mailScope {
		t.Fatalf("post refresh = %d %v", status, ans)
	}

	// 3. Public static client (auth_method: none): rejects client_secret, succeeds with PKCE alone.
	code = issueAuthCode("dot-public")
	f = tokenForm()
	f.Set("client_id", "dot-public")
	f.Set("client_secret", "unexpected")
	if status, ans, _ := postToken(f, ""); status != http.StatusBadRequest || ans["error"] != "invalid_client" {
		t.Fatalf("none client with secret = %d %v", status, ans)
	}
	f.Del("client_secret")
	if status, ans, _ := postToken(f, ""); status != http.StatusOK || ans["scope"] != mailScope {
		t.Fatalf("none client exchange = %d %v", status, ans)
	}
}

func TestStaticOAuthClientConfigValidation(t *testing.T) {
	base := func(clients []staticClient) config {
		c := settings(t)
		c.OAuthClients = clients
		return c
	}
	validHash := hashSecret("test-" + rand.Text())
	for _, tc := range []struct {
		name    string
		clients []staticClient
		wantErr string
	}{
		{
			name:    "plaintext secret rejected",
			clients: []staticClient{{ClientID: "c1", SecretHash: "not-a-sha256-hex", AuthMethod: "client_secret_basic", RedirectURIs: []string{testRedirect}}},
			wantErr: "client_secret_sha256",
		},
		{
			name:    "uppercase sha256 rejected",
			clients: []staticClient{{ClientID: "c1", SecretHash: strings.ToUpper(validHash), AuthMethod: "client_secret_basic", RedirectURIs: []string{testRedirect}}},
			wantErr: "client_secret_sha256",
		},
		{
			name:    "secret with none rejected",
			clients: []staticClient{{ClientID: "c1", SecretHash: validHash, AuthMethod: "none", RedirectURIs: []string{testRedirect}}},
			wantErr: "must be empty",
		},
		{
			name: "duplicate client_id rejected",
			clients: []staticClient{
				{ClientID: "dup", AuthMethod: "none", RedirectURIs: []string{testRedirect}},
				{ClientID: "dup", AuthMethod: "none", RedirectURIs: []string{testRedirect}},
			},
			wantErr: "duplicate client_id",
		},
		{
			name:    "colon in client_id rejected",
			clients: []staticClient{{ClientID: "bad:id", AuthMethod: "none", RedirectURIs: []string{testRedirect}}},
			wantErr: "client_id",
		},
		{
			name:    "unsupported auth method rejected",
			clients: []staticClient{{ClientID: "c1", SecretHash: validHash, AuthMethod: "private_key_jwt", RedirectURIs: []string{testRedirect}}},
			wantErr: "unsupported token_endpoint_auth_method",
		},
		{
			name:    "default basic when hash provided",
			clients: []staticClient{{ClientID: "c1", SecretHash: validHash, RedirectURIs: []string{testRedirect}}},
		},
		{
			name:    "default none when hash omitted",
			clients: []staticClient{{ClientID: "c2", RedirectURIs: []string{testRedirect}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := base(tc.clients)
			err := c.validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("validate = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("validate = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
	if got := (staticClient{ClientID: "c1", SecretHash: validHash}).effectiveAuthMethod(); got != "client_secret_basic" {
		t.Fatalf("effectiveAuthMethod with hash = %q", got)
	}
	if got := (staticClient{ClientID: "c2"}).effectiveAuthMethod(); got != "none" {
		t.Fatalf("effectiveAuthMethod without hash = %q", got)
	}
}

func TestMCPToolAnnotations(t *testing.T) {
	st := testState(t)
	cfg := &config{Origin: "https://door.example.com", Root: "/queue", RequestsPerMinute: 100}
	token := newSecret("writer")
	if err := st.writeSeat(seat{Name: "writer", Root: cfg.Root, Resource: cfg.resource(), Active: true, Token: hashSecret(token)}); err != nil {
		t.Fatal(err)
	}
	d := &door{state: st, log: log.New(io.Discard, "", 0)}
	d.config.Store(cfg)

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: cfg.resource(), DisableStandaloneSSE: true, MaxRetries: -1,
		HTTPClient: &http.Client{Transport: inProcess{d.handler([]byte("key")), token}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	list, err := session.ListTools(t.Context(), &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		readOnly, idempotent, destructive, openWorld bool
	}{
		"who":   {readOnly: true, idempotent: true, destructive: false, openWorld: false},
		"read":  {readOnly: true, idempotent: true, destructive: false, openWorld: false},
		"done":  {readOnly: false, idempotent: true, destructive: false, openWorld: false},
		"send":  {readOnly: false, idempotent: false, destructive: false, openWorld: true},
		"reply": {readOnly: false, idempotent: true, destructive: false, openWorld: true},
	}
	if len(list.Tools) != len(want) {
		t.Fatalf("got %d tools, want %d", len(list.Tools), len(want))
	}
	for _, tool := range list.Tools {
		exp, ok := want[tool.Name]
		if !ok {
			t.Fatalf("unexpected tool %q", tool.Name)
		}
		a := tool.Annotations
		if a == nil || a.DestructiveHint == nil || a.OpenWorldHint == nil {
			t.Fatalf("tool %q missing explicit annotations: %+v", tool.Name, a)
		}
		if a.ReadOnlyHint != exp.readOnly || a.IdempotentHint != exp.idempotent || *a.DestructiveHint != exp.destructive || *a.OpenWorldHint != exp.openWorld {
			t.Fatalf("tool %q annotations = (ro=%t idem=%t dest=%t open=%t), want %+v",
				tool.Name, a.ReadOnlyHint, a.IdempotentHint, *a.DestructiveHint, *a.OpenWorldHint, exp)
		}
	}
}

func TestDisableDynamicRegistration(t *testing.T) {
	st := testState(t)
	staticSecret := "test-" + rand.Text()
	cfg := settings(t)
	cfg.Origin = "https://door.example.com"
	cfg.RequestsPerMinute = 100
	cfg.OAuthClients = []staticClient{{
		ClientID:     "static-client",
		SecretHash:   hashSecret(staticSecret),
		AuthMethod:   "client_secret_basic",
		RedirectURIs: []string{testRedirect},
	}}
	writeConfig := func(c config) {
		t.Helper()
		data, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(st.dir, configName), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig(cfg)

	fixedToken := newSecret("tokenbot")
	if err := st.writeSeat(seat{
		Name: "tokenbot", Root: cfg.Root, Resource: cfg.resource(), Active: true, Token: hashSecret(fixedToken),
	}); err != nil {
		t.Fatal(err)
	}

	d := &door{state: st, log: log.New(io.Discard, "", 0)}
	loaded, err := loadConfig(st.dir)
	if err != nil {
		t.Fatal(err)
	}
	d.config.Store(loaded)
	o := &oauthDoor{door: d, handler: d.handler([]byte("key"))}

	checkMetadata := func(wantRegistration bool) {
		t.Helper()
		asResp := o.request(http.MethodGet, "/.well-known/oauth-authorization-server", "", "")
		oidcResp := o.request(http.MethodGet, "/.well-known/openid-configuration", "", "")
		if asResp.Code != http.StatusOK || oidcResp.Code != http.StatusOK {
			t.Fatalf("metadata status = %d / %d", asResp.Code, oidcResp.Code)
		}
		if asResp.Body.String() != oidcResp.Body.String() {
			t.Fatalf("openid-configuration != oauth-authorization-server")
		}
		var meta map[string]any
		if err := json.Unmarshal(asResp.Body.Bytes(), &meta); err != nil {
			t.Fatal(err)
		}
		_, hasReg := meta["registration_endpoint"]
		if hasReg != wantRegistration {
			t.Fatalf("registration_endpoint present = %t, want %t (meta=%v)", hasReg, wantRegistration, meta)
		}
	}

	// Default (false): metadata advertises registration_endpoint and POST /register succeeds.
	checkMetadata(true)
	if status, ans := o.post(registerPath, `{"redirect_uris":["`+testRedirect+`"]}`); status != http.StatusCreated || ans["client_id"] == "" {
		t.Fatalf("register while enabled = %d %v", status, ans)
	}

	// Hot-reload disable_dynamic_registration: true.
	var cert atomic.Pointer[tls.Certificate]
	cfg.DisableDynamicRegistration = true
	writeConfig(cfg)
	if err := d.reload(&cert); err != nil {
		t.Fatalf("reload(true) = %v", err)
	}
	checkMetadata(false)

	// Refused before touching rate limiter or minting a client_id.
	for i := range maxLoginsPerMinute + 5 {
		w := o.request(http.MethodPost, registerPath, `{"redirect_uris":["`+testRedirect+`"]}`, "")
		if w.Code != http.StatusNotFound {
			t.Fatalf("register #%d while disabled = %d, want 404", i, w.Code)
		}
		if strings.Contains(w.Body.String(), "client_id") {
			t.Fatalf("register while disabled minted a client_id: %s", w.Body.String())
		}
	}

	// Static oauth_clients flow still succeeds.
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	loginCode := newLoginCode("writer")
	if err := st.writeSeat(seat{
		Name: "writer", Root: cfg.Root, Resource: cfg.resource(), Active: true,
		LoginCode: &expiring{Hash: hashSecret(loginCode), Expires: time.Now().Add(loginCodeLife)},
	}); err != nil {
		t.Fatal(err)
	}
	query := url.Values{
		"client_id": {"static-client"}, "redirect_uri": {testRedirect},
		"resource": {cfg.resource()}, "response_type": {"code"},
		"code_challenge_method": {"S256"}, "code_challenge": {challenge}, "scope": {mailScope},
	}
	authResp := o.request(http.MethodPost, authorizePath+"?"+query.Encode(), url.Values{"code": {loginCode}}.Encode(), "")
	back, err := url.Parse(authResp.Header().Get("Location"))
	if err != nil || back.Query().Get("code") == "" {
		t.Fatalf("static authorize while DCR disabled = %d %v", authResp.Code, err)
	}
	tokenForm := url.Values{
		"grant_type": {"authorization_code"}, "redirect_uri": {testRedirect},
		"code": {back.Query().Get("code")}, "code_verifier": {verifier}, "scope": {mailScope},
	}
	req := httptest.NewRequest(http.MethodPost, cfg.Origin+tokenPath, strings.NewReader(tokenForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(url.QueryEscape("static-client")+":"+url.QueryEscape(staticSecret))))
	tokRec := httptest.NewRecorder()
	o.handler.ServeHTTP(tokRec, req)
	if tokRec.Code != http.StatusOK {
		t.Fatalf("static token exchange while DCR disabled = %d %s", tokRec.Code, tokRec.Body.String())
	}

	// Fixed bearer token MCP login still succeeds.
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: cfg.resource(), DisableStandaloneSSE: true, MaxRetries: -1,
		HTTPClient: &http.Client{Transport: inProcess{o.handler, fixedToken}},
	}, nil)
	if err != nil {
		t.Fatalf("fixed bearer token connect while DCR disabled = %v", err)
	}
	if _, err := session.ListTools(t.Context(), &mcp.ListToolsParams{}); err != nil {
		t.Fatalf("fixed bearer token ListTools while DCR disabled = %v", err)
	}

	// Hot-reload disable_dynamic_registration: false re-enables registration cleanly.
	cfg.DisableDynamicRegistration = false
	writeConfig(cfg)
	if err := d.reload(&cert); err != nil {
		t.Fatalf("reload(false) = %v", err)
	}
	checkMetadata(true)
	if status, ans := o.post(registerPath, `{"redirect_uris":["`+testRedirect+`"]}`); status != http.StatusCreated || ans["client_id"] == "" {
		t.Fatalf("register after re-enabling = %d %v", status, ans)
	}
}

// Regression test for issue #3194: spraying 10,001 distinct IPv6 /64 prefixes at
// /register or /authorize saturated the shared 10k-entry rate limiter and
// caused legitimate unseen IPs hitting /token to receive 429.
func TestOAuthRateLimiterIsolationAndEviction(t *testing.T) {
	o := newOAuthDoor(t)
	_, refresh := o.tokens(t)

	callAs := func(method, path, body, ip string) int {
		r := httptest.NewRequest(method, o.config.Load().Origin+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:50000"
		r.Header.Set("X-Forwarded-For", ip)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		o.handler.ServeHTTP(w, r)
		return w.Code
	}

	// Spray 10,001 unique IPv6 /64 prefixes at /register and /authorize.
	for i := range maxClients + 1 {
		ip := fmt.Sprintf("2001:db8:1:%x::1", i)
		if code := callAs(http.MethodPost, registerPath, "{}", ip); code == http.StatusTooManyRequests {
			t.Fatalf("register spray #%d unexpectedly hit 429", i)
		}
		if code := callAs(http.MethodGet, authorizePath, "", ip); code == http.StatusTooManyRequests {
			t.Fatalf("authorize spray #%d unexpectedly hit 429", i)
		}
	}

	// A legitimate unseen IP refreshing a token on /token must succeed (not 429).
	refreshBody := url.Values{
		"grant_type": {"refresh_token"}, "client_id": {o.client}, "refresh_token": {refresh},
	}.Encode()
	r := httptest.NewRequest(http.MethodPost, o.config.Load().Origin+tokenPath, strings.NewReader(refreshBody))
	r.RemoteAddr = "127.0.0.1:50000"
	r.Header.Set("X-Forwarded-For", "198.51.100.77")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	o.handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("legitimate /token refresh after /register and /authorize spray = %d %s", w.Code, w.Body.String())
	}
	var refreshed map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &refreshed); err != nil {
		t.Fatal(err)
	}
	refresh = refreshed["refresh_token"].(string)

	// Spray 10,001 unique IPv6 /64 prefixes directly at /token; bounded LRU
	// eviction must still admit an unseen legitimate client IP.
	for i := range maxClients + 1 {
		ip := fmt.Sprintf("2001:db8:2:%x::1", i)
		if code := callAs(http.MethodPost, tokenPath, "grant_type=invalid", ip); code == http.StatusTooManyRequests {
			t.Fatalf("token spray #%d unexpectedly hit 429", i)
		}
	}
	refreshBody = url.Values{
		"grant_type": {"refresh_token"}, "client_id": {o.client}, "refresh_token": {refresh},
	}.Encode()
	if code := callAs(http.MethodPost, tokenPath, refreshBody, "198.51.100.88"); code != http.StatusOK {
		t.Fatalf("legitimate /token refresh after /token spray = %d, want 200", code)
	}

	// Negative control: exceeding per-IP limit on /token still returns 429,
	// while the same IP on /authorize remains isolated.
	const noisyIP = "203.0.113.9"
	for range maxLoginsPerMinute {
		if code := callAs(http.MethodPost, tokenPath, "grant_type=invalid", noisyIP); code == http.StatusTooManyRequests {
			t.Fatal("noisy IP hit 429 before maxLoginsPerMinute")
		}
	}
	if code := callAs(http.MethodPost, tokenPath, "grant_type=invalid", noisyIP); code != http.StatusTooManyRequests {
		t.Fatalf("noisy IP after /token limit = %d, want 429", code)
	}
	if code := callAs(http.MethodGet, authorizePath, "", noisyIP); code == http.StatusTooManyRequests {
		t.Fatalf("noisy IP on /authorize = %d, want isolated from /token limit", code)
	}
}
