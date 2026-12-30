package board

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/passkey"
)

const (
	openLinkProxy = "https://board.example.test"
	openLinkHost  = "board.example.test"
)

type openLinkFixture struct {
	*signoffFixture
	openKey    passkey.Key
	keyReads   atomic.Int32
	ownerReads atomic.Int32
}

type openLinkIssued struct {
	ID            string   `json:"id"`
	Nonce         string   `json:"nonce"`
	IssuedAt      string   `json:"issued_at"`
	Challenge     string   `json:"challenge"`
	RPID          string   `json:"rp_id"`
	CredentialIDs []string `json:"credential_ids"`
}

type openLinkAnswer struct {
	ID, Nonce, IssuedAt, Challenge                     string
	CredentialID, ClientData, Authenticator, Signature string
}

func newOpenLinkFixture(t *testing.T) *openLinkFixture {
	t.Helper()
	f := &openLinkFixture{signoffFixture: newSignoffFixture(t)}
	f.openKey = f.key
	f.openKey.CredentialID, f.openKey.RPID = "credential-open", openLinkHost
	f.live.ProxyOrigin = openLinkProxy
	f.live.OpenLinkKey = []byte("0123456789abcdef0123456789abcdef")
	keys := signoffKeysOf(&f.key, &f.openKey)
	f.live.SetSignoffKeys(func(host string) ([]passkey.Registered, error) {
		f.keyReads.Add(1)
		return keys(host)
	})
	f.live.OwnerOpen = func(context.Context) ([]byte, error) {
		f.ownerReads.Add(1)
		return []byte(`{"coverage":{"complete":true},"requests":[]}`), nil
	}
	return f
}

func (f *openLinkFixture) request(method, path, origin string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, openLinkProxy+path, bytes.NewReader(body))
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	response := httptest.NewRecorder()
	f.live.Handler("read-token", "localhost:1234").ServeHTTP(response, req)
	return response
}

func openLinkAnswerBody(wire openLinkAnswer) []byte {
	fields := map[string]string{
		"id": wire.ID, "nonce": wire.Nonce, "issued_at": wire.IssuedAt, "challenge": wire.Challenge,
		"credential_id": wire.CredentialID, "client_data_json": wire.ClientData,
		"authenticator_data": wire.Authenticator, "signature": wire.Signature,
	}
	raw, _ := json.Marshal(fields)
	return raw
}

func (f *openLinkFixture) issue(t *testing.T) openLinkIssued {
	t.Helper()
	return f.issueID(t, "")
}

func (f *openLinkFixture) issueID(t *testing.T, id string) openLinkIssued {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"id": id})
	response := f.request(http.MethodPost, "/open-link/challenge", openLinkProxy, body)
	if response.Code != http.StatusOK {
		t.Fatalf("challenge HTTP %d: %s", response.Code, response.Body.String())
	}
	var issued openLinkIssued
	if err := json.Unmarshal(response.Body.Bytes(), &issued); err != nil {
		t.Fatal(err)
	}
	issued.ID = id
	return issued
}

func (f *openLinkFixture) answerBody(t *testing.T, issued openLinkIssued) []byte {
	t.Helper()
	challenge, err := base64.RawURLEncoding.DecodeString(issued.Challenge)
	if err != nil {
		t.Fatal(err)
	}
	clientData, authData, signature := signoffAssertion(f.private, challenge, openLinkProxy, openLinkHost, 0x05)
	return openLinkAnswerBody(openLinkAnswer{ID: issued.ID, Nonce: issued.Nonce, IssuedAt: issued.IssuedAt, Challenge: issued.Challenge,
		CredentialID: f.openKey.CredentialID, ClientData: clientData, Authenticator: authData, Signature: signature})
}

func (f *openLinkFixture) answer(t *testing.T, issued openLinkIssued) *httptest.ResponseRecorder {
	t.Helper()
	return f.request(http.MethodPost, "/open-link/answer", openLinkProxy, f.answerBody(t, issued))
}

// Review finding: a valid request-id link must serve the same Inbox sign-in page.
func TestOpenLinkPageIsStaticAndTokenless(t *testing.T) {
	f := newOpenLinkFixture(t)
	first := f.request(http.MethodGet, "/open/", "", nil)
	second := f.request(http.MethodGet, "/open/", "", nil)
	identified := f.request(http.MethodGet, "/open/request-id_1.2-test", "", nil)
	if first.Code != http.StatusOK || identified.Code != http.StatusOK || first.Body.String() != second.Body.String() || first.Body.String() != identified.Body.String() {
		t.Fatalf("open page HTTP %d and %d, id page %d", first.Code, second.Code, identified.Code)
	}
	body := first.Body.String()
	for _, secret := range []string{"read-token", "private board page", "credential-open", "request-id_1.2-test"} {
		if strings.Contains(body, secret) {
			t.Fatalf("open page contains %q", secret)
		}
	}
	for _, want := range []string{"default-src 'none'", "script-src 'sha256-", "connect-src 'self'", "frame-ancestors 'none'", "base-uri 'none'", "form-action 'none'"} {
		if !strings.Contains(first.Header().Get("Content-Security-Policy"), want) {
			t.Errorf("CSP lacks %q: %q", want, first.Header().Get("Content-Security-Policy"))
		}
	}
	for _, path := range []string{"/open", "/open/-request", "/open/_request", "/open/.request", "/open/request!", "/open/request/more", "/open/%69d", "/open/a%2Fb", "/open/" + strings.Repeat("a", 129), "/open//", "/open/../open/"} {
		if response := f.request(http.MethodGet, path, "", nil); response.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, response.Code)
		}
	}
	local := httptest.NewRequest(http.MethodGet, "http://localhost:1234/open/", nil)
	response := httptest.NewRecorder()
	f.live.Handler("read-token", "localhost:1234").ServeHTTP(response, local)
	if response.Code != http.StatusNotFound {
		t.Errorf("localhost open page = %d, want 404", response.Code)
	}
	withoutProxy := &Live{}
	response = httptest.NewRecorder()
	withoutProxy.Handler("read-token", openLinkHost).ServeHTTP(response, httptest.NewRequest(http.MethodGet, openLinkProxy+"/open/", nil))
	if response.Code != http.StatusNotFound || f.keyReads.Load() != 0 {
		t.Errorf("no-proxy page = %d, key reads = %d", response.Code, f.keyReads.Load())
	}
	if response := f.answer(t, f.issue(t)); response.Code != http.StatusOK || response.Body.String() != "{\"target\":\"/read-token/#inbox\"}\n" {
		t.Errorf("answer after id page HTTP %d body=%q", response.Code, response.Body.String())
	}
}

// Review finding: an older non-discoverable passkey needs removal before registration can replace it.
func TestOpenLinkPageExplainsOlderPasskeyReplacement(t *testing.T) {
	if !strings.Contains(openLinkPage, "amq-board passkey remove &lt;name&gt;") {
		t.Fatal("open-link page lacks the older-passkey removal command")
	}
}

// Review finding: unsupported browsers lost the Safari or Chrome instruction, and discovery had no timeout.
func TestOpenLinkPageBrowserSupportAndTimeout(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	harness := `const assert = require("assert");
var nodes = {button:{disabled:false}, error:{textContent:""}, add:{textContent:""}};
var document = {querySelector(selector){if(selector === "button")return nodes.button;if(selector === "#error")return nodes.error;if(selector === "#add")return nodes.add;throw Error(selector);}};
var window = globalThis;
var location = {origin:"https://board.example.test", pathname:"/open/", target:"", replace(target){this.target=target;}};
var posts = 0, getRequests = [];
Object.defineProperty(globalThis, "navigator", {value:{credentials:{get:async function(request){getRequests.push(request);if(!window.PublicKeyCredential)throw Error("unsupported");return {id:"credential",response:{clientDataJSON:new Uint8Array([1]).buffer,authenticatorData:new Uint8Array([2]).buffer,signature:new Uint8Array([3]).buffer}};}}}, configurable:true});
function fetch(path){posts++;if(path === "/open-link/challenge")return Promise.resolve({ok:true,json:async()=>({challenge:"AAAA",nonce:"nonce",issued_at:"now",rp_id:"board.example.test"})});return Promise.resolve({ok:true,json:async()=>({target:"/read-token/#inbox"})});}
` + openLinkScript + `
(async function(){
  await nodes.button.onclick();
  assert.strictEqual(nodes.error.textContent, "Open this link in Safari or Chrome.");
  assert.strictEqual(posts, 0);
  assert.strictEqual(getRequests.length, 0);
  window.PublicKeyCredential = function(){};
  await nodes.button.onclick();
  assert.strictEqual(getRequests.length, 1);
  assert.strictEqual(getRequests[0].publicKey.timeout, 60000);
  assert.strictEqual(location.target, "/read-token/#inbox");
})().catch(function(error){console.error(error);process.exit(1);});
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("open-link browser script: %v\n%s", err, output)
	}
}

func TestOpenLinkChallengeAndAnswer(t *testing.T) {
	f := newOpenLinkFixture(t)
	issued := f.issue(t)
	if f.keyReads.Load() != 0 || issued.CredentialIDs == nil || len(issued.CredentialIDs) != 0 || issued.RPID != openLinkHost {
		t.Fatalf("challenge key reads=%d allowed=%v rp=%q", f.keyReads.Load(), issued.CredentialIDs, issued.RPID)
	}
	nonce, err := base64.RawURLEncoding.DecodeString(issued.Nonce)
	if err != nil || len(nonce) != 32 {
		t.Fatalf("nonce length=%d err=%v", len(nonce), err)
	}
	challenge, err := base64.RawURLEncoding.DecodeString(issued.Challenge)
	if err != nil || len(challenge) != 32 {
		t.Fatalf("challenge length=%d err=%v", len(challenge), err)
	}
	response := f.answer(t, issued)
	if response.Code != http.StatusOK || response.Body.String() != "{\"target\":\"/read-token/#inbox\"}\n" || f.keyReads.Load() != 1 {
		t.Fatalf("answer HTTP %d body=%q key reads=%d", response.Code, response.Body.String(), f.keyReads.Load())
	}
	if replay := f.answer(t, issued); replay.Code == http.StatusOK || strings.Contains(replay.Body.String(), "read-token") || f.keyReads.Load() != 1 {
		t.Fatalf("replay HTTP %d body=%q key reads=%d", replay.Code, replay.Body.String(), f.keyReads.Load())
	}
	badIssued := f.issue(t)
	badBody := f.answerBody(t, badIssued)
	var fields map[string]string
	if err := json.Unmarshal(badBody, &fields); err != nil {
		t.Fatal(err)
	}
	fields["signature"] = base64.RawURLEncoding.EncodeToString(make([]byte, 64))
	badBody, _ = json.Marshal(fields)
	if bad := f.request(http.MethodPost, "/open-link/answer", openLinkProxy, badBody); bad.Code == http.StatusOK || strings.Contains(bad.Body.String(), "read-token") {
		t.Fatalf("bad signature HTTP %d body=%q", bad.Code, bad.Body.String())
	}
	if retry := f.answer(t, badIssued); retry.Code != http.StatusOK {
		t.Fatalf("valid retry after bad signature HTTP %d body=%q", retry.Code, retry.Body.String())
	}
}

func openLinkPublicItems(items ...OwnerItem) []OwnerItem {
	model := Model{labelKey: testLabelKey, Inbox: Inbox{Items: items}}
	publicMessageReferences(&model)
	return model.Inbox.Items
}

// Review finding: card anchors must use public item IDs, and unreadable lists must not claim a closed request.
func TestOpenLinkFindsRequestCard(t *testing.T) {
	const id = "request-id"
	open := `{"coverage":{"complete":true},"requests":[{"id":"request-id"}]}`
	incomplete := `{"coverage":{"complete":false},"requests":[{"id":"request-id"}]}`
	card := openLinkPublicItems(OwnerItem{ID: "/root#request-id", messageKey: "/root#request-id"})
	for _, tc := range []struct {
		name, list, target, notice string
		items                      []OwnerItem
		err                        error
	}{
		{name: "open card", list: open, items: card, target: inboxAnchor(card[0].ID)},
		{name: "closed or unknown", list: `{"coverage":{"complete":true},"requests":[]}`, target: "inbox/answered", notice: "No open request has this link. It may be answered already."},
		{name: "board view is stale", list: open, target: "inbox", notice: "This request reaches the board within about a minute."},
		{name: "duplicate cards", list: open, items: openLinkPublicItems(OwnerItem{ID: "/one#request-id", messageKey: "/one#request-id"}, OwnerItem{ID: "/two#request-id", messageKey: "/two#request-id"}), target: "inbox"},
		{name: "incomplete list", list: incomplete, items: card, target: inboxAnchor(card[0].ID), notice: "The board could not read every request."},
		{name: "list read failed", err: errors.New("read failed"), target: "inbox", notice: "The board could not read every request."},
		{name: "empty list output", target: "inbox", notice: "The board could not read every request."},
		{name: "bad list JSON", list: `{"coverage":`, target: "inbox", notice: "The board could not read every request."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenLinkFixture(t)
			f.live.model.Inbox.Items = tc.items
			f.live.OwnerOpen = func(context.Context) ([]byte, error) {
				f.ownerReads.Add(1)
				return []byte(tc.list), tc.err
			}
			response := f.answer(t, f.issueID(t, id))
			var got struct{ Target, Notice string }
			if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if response.Code != http.StatusOK || got.Target != "/read-token/#"+tc.target || got.Notice != tc.notice || f.ownerReads.Load() != 1 {
				t.Fatalf("HTTP %d target=%q notice=%q owner reads=%d", response.Code, got.Target, got.Notice, f.ownerReads.Load())
			}
			if strings.HasPrefix(tc.target, "inbox-") {
				var page bytes.Buffer
				if err := writeLiveHTML(&page, f.live.model, "read-token", ""); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(page.String(), `id="`+tc.target+`"`) {
					t.Fatalf("target %q is not on the rendered page", tc.target)
				}
			}
		})
	}
}

// Review finding: distinct key and signature refusals exposed which passkey check failed.
func TestOpenLinkRefusalsAreUniform(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reader SignoffKeys
		change func(map[string]string)
	}{
		{name: "no registered passkey", reader: func(string) ([]passkey.Registered, error) { return nil, nil }},
		{name: "unregistered passkey", change: func(fields map[string]string) { fields["credential_id"] = "unknown" }},
		{name: "invalid signature", change: func(fields map[string]string) {
			fields["signature"] = base64.RawURLEncoding.EncodeToString(make([]byte, 64))
		}},
		{name: "unreadable key file", reader: func(string) ([]passkey.Registered, error) { return nil, errors.New("read failed") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenLinkFixture(t)
			if tc.reader != nil {
				f.live.SetSignoffKeys(tc.reader)
			}
			body := f.answerBody(t, f.issue(t))
			if tc.change != nil {
				var fields map[string]string
				if err := json.Unmarshal(body, &fields); err != nil {
					t.Fatal(err)
				}
				tc.change(fields)
				body, _ = json.Marshal(fields)
			}
			response := f.request(http.MethodPost, "/open-link/answer", openLinkProxy, body)
			if response.Code != http.StatusForbidden || response.Body.String() != "{\"reason\":\"open-link sign-in refused\"}\n" {
				t.Fatalf("HTTP %d body=%q", response.Code, response.Body.String())
			}
		})
	}
}

// Review finding: a blocked owner list must end at its context deadline and return the Inbox fallback.
func TestOpenLinkOwnerListDeadlineFallback(t *testing.T) {
	f := newOpenLinkFixture(t)
	f.live.OwnerOpen = func(ctx context.Context) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	body := f.answerBody(t, f.issueID(t, "request-id"))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, openLinkProxy+"/open-link/answer", bytes.NewReader(body)).WithContext(ctx)
	req.Header.Set("Origin", openLinkProxy)
	response := httptest.NewRecorder()
	start := time.Now()
	f.live.Handler("read-token", "localhost:1234").ServeHTTP(response, req)
	var got struct{ Target, Notice string }
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Target != "/read-token/#inbox" || got.Notice != "The board could not read every request." || time.Since(start) > 2*time.Second {
		t.Fatalf("target=%q notice=%q elapsed=%s", got.Target, got.Notice, time.Since(start))
	}
}

// Review finding: an owner list needs a bounded context even when the request has no deadline.
func TestOpenLinkOwnerListAddsDeadline(t *testing.T) {
	f := newOpenLinkFixture(t)
	f.live.OwnerOpen = func(ctx context.Context) ([]byte, error) {
		deadline, ok := ctx.Deadline()
		if !ok {
			return []byte(`{"coverage":{"complete":true},"requests":[]}`), nil
		}
		if remaining := time.Until(deadline); remaining <= 0 || remaining > 10*time.Second {
			t.Errorf("owner-list deadline is %s away", remaining)
		}
		return nil, context.DeadlineExceeded
	}
	response := f.answer(t, f.issueID(t, "request-id"))
	var got struct{ Target, Notice string }
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Target != "/read-token/#inbox" || got.Notice != "The board could not read every request." {
		t.Fatalf("target=%q notice=%q", got.Target, got.Notice)
	}
}

// Review finding: the throttled summary must separate unreadable key files from other sign-in failures.
func TestOpenLinkFailureSummaryCountsKeyReads(t *testing.T) {
	f := newOpenLinkFixture(t)
	var logs []string
	f.live.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	unreadable := func(string) ([]passkey.Registered, error) {
		return nil, errors.New("/private/passkeys.json: read failed")
	}
	keyBody := f.answerBody(t, f.issue(t))
	otherBody := f.answerBody(t, f.issue(t))
	var fields map[string]string
	if err := json.Unmarshal(otherBody, &fields); err != nil {
		t.Fatal(err)
	}
	fields["signature"] = base64.RawURLEncoding.EncodeToString(make([]byte, 64))
	otherBody, _ = json.Marshal(fields)
	answer := func(body []byte) {
		t.Helper()
		if response := f.request(http.MethodPost, "/open-link/answer", openLinkProxy, body); response.Code != http.StatusForbidden {
			t.Fatalf("answer HTTP %d body=%q", response.Code, response.Body.String())
		}
	}
	f.live.SetSignoffKeys(unreadable)
	answer(keyBody)
	answer(keyBody)
	f.live.SetSignoffKeys(signoffKeysOf(&f.key, &f.openKey))
	answer(otherBody)
	f.now = f.now.Add(time.Minute)
	keyBody = f.answerBody(t, f.issue(t))
	f.live.SetSignoffKeys(unreadable)
	answer(keyBody)
	if len(logs) == 0 {
		t.Fatal("no failure logs")
	}
	if logs[len(logs)-1] != "open-link sign-in failures: 3 (key file unreadable: 2, last error: /private/passkeys.json: read failed)" {
		t.Fatalf("last log=%q, all logs=%q", logs[len(logs)-1], logs)
	}
	if !strings.Contains(logs[len(logs)-1], "/private/passkeys.json") {
		t.Fatalf("summary lacks the last key path: %q", logs[len(logs)-1])
	}
}

// Review finding: a key-file flood needs one summary with its last error, and a repaired file must clear it.
func TestOpenLinkKeyReadFailuresUseSummary(t *testing.T) {
	f := newOpenLinkFixture(t)
	f.live.SetSignoffKeys(func(string) ([]passkey.Registered, error) {
		return nil, errors.New("/private/passkeys.json: read failed")
	})
	var logs strings.Builder
	f.live.Logf = func(format string, args ...any) { _, _ = fmt.Fprintf(&logs, format+"\n", args...) }
	body := f.answerBody(t, f.issue(t))
	for range 201 {
		if response := f.request(http.MethodPost, "/open-link/answer", openLinkProxy, body); response.Code != http.StatusForbidden {
			t.Fatalf("answer HTTP %d", response.Code)
		}
	}
	const first = "open-link sign-in failures: 1 (key file unreadable: 1, last error: /private/passkeys.json: read failed)\n"
	if logs.String() != first {
		t.Fatalf("logs=%q", logs.String())
	}
	f.now = f.now.Add(time.Minute)
	body = f.answerBody(t, f.issue(t))
	if response := f.request(http.MethodPost, "/open-link/answer", openLinkProxy, body); response.Code != http.StatusForbidden {
		t.Fatalf("flush answer HTTP %d", response.Code)
	}
	const second = "open-link sign-in failures: 201 (key file unreadable: 201, last error: /private/passkeys.json: read failed)\n"
	f.now = f.now.Add(time.Minute)
	f.live.SetSignoffKeys(signoffKeysOf(&f.key, &f.openKey))
	body = f.answerBody(t, f.issue(t))
	var fields map[string]string
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	fields["signature"] = base64.RawURLEncoding.EncodeToString(make([]byte, 64))
	body, _ = json.Marshal(fields)
	if response := f.request(http.MethodPost, "/open-link/answer", openLinkProxy, body); response.Code != http.StatusForbidden {
		t.Fatalf("later answer HTTP %d", response.Code)
	}
	if logs.String() != first+second+"open-link sign-in failures: 1\n" {
		t.Fatalf("summary kept an old key error: logs=%q", logs.String())
	}
}

// Review finding: alternate base64 text for a used nonce replayed the board token.
func TestOpenLinkRejectsNonCanonicalNonceReplay(t *testing.T) {
	f := newOpenLinkFixture(t)
	issued := f.issue(t)
	body := f.answerBody(t, issued)
	if response := f.request(http.MethodPost, "/open-link/answer", openLinkProxy, body); response.Code != http.StatusOK {
		t.Fatalf("first answer HTTP %d", response.Code)
	}
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	last := strings.IndexByte(alphabet, issued.Nonce[len(issued.Nonce)-1])
	if last < 0 {
		t.Fatal("nonce is not raw base64url")
	}
	variant := issued.Nonce[:len(issued.Nonce)-1] + string(alphabet[last^1])
	wantNonce, _ := base64.RawURLEncoding.DecodeString(issued.Nonce)
	for _, nonce := range []string{issued.Nonce + "\n", variant} {
		decoded, err := base64.RawURLEncoding.DecodeString(nonce)
		if err != nil || !bytes.Equal(decoded, wantNonce) {
			t.Fatalf("nonce variant does not preserve its bytes: %q", nonce)
		}
		var fields map[string]string
		if err := json.Unmarshal(body, &fields); err != nil {
			t.Fatal(err)
		}
		fields["nonce"] = nonce
		changed, _ := json.Marshal(fields)
		response := f.request(http.MethodPost, "/open-link/answer", openLinkProxy, changed)
		if response.Code != http.StatusForbidden || strings.Contains(response.Body.String(), "read-token") {
			t.Errorf("nonce %q HTTP %d body=%q", nonce, response.Code, response.Body.String())
		}
	}
	if f.keyReads.Load() != 1 {
		t.Fatalf("replays read keys %d times, want only the first answer", f.keyReads.Load())
	}
}

func TestOpenLinkRequestChecksPrecedeKeyReads(t *testing.T) {
	f := newOpenLinkFixture(t)
	issued := f.issue(t)
	body := f.answerBody(t, issued)
	for _, tc := range []struct {
		name, path, origin string
		duplicateOrigin    bool
	}{
		{name: "missing origin", path: "/open-link/answer"},
		{name: "wrong origin", path: "/open-link/answer", origin: "https://attacker.example.test"},
		{name: "duplicate origin", path: "/open-link/answer", origin: openLinkProxy, duplicateOrigin: true},
		{name: "query", path: "/open-link/answer?x=1", origin: openLinkProxy},
		{name: "force query", path: "/open-link/answer?", origin: openLinkProxy},
		{name: "cleaned path", path: "/open-link/../open-link/answer", origin: openLinkProxy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, openLinkProxy+tc.path, bytes.NewReader(body))
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.duplicateOrigin {
				req.Header["Origin"] = []string{openLinkProxy, openLinkProxy}
			}
			response := httptest.NewRecorder()
			f.live.Handler("read-token", "localhost:1234").ServeHTTP(response, req)
			if response.Code == http.StatusOK || strings.Contains(response.Body.String(), "read-token") {
				t.Fatalf("HTTP %d body=%q", response.Code, response.Body.String())
			}
		})
	}
	if f.keyReads.Load() != 0 {
		t.Fatalf("refused requests read keys %d times", f.keyReads.Load())
	}
	if response := f.answer(t, issued); response.Code != http.StatusOK {
		t.Fatalf("valid answer after refusals = %d", response.Code)
	}
}

// Review finding: a changed request id must fail before any owner-list lookup.
func TestOpenLinkChallengeBindingAndExpiry(t *testing.T) {
	f := newOpenLinkFixture(t)
	issued := f.issue(t)
	changed := f.answerBody(t, issued)
	var fields map[string]string
	if err := json.Unmarshal(changed, &fields); err != nil {
		t.Fatal(err)
	}
	fields["id"] = "request-id"
	changed, _ = json.Marshal(fields)
	if response := f.request(http.MethodPost, "/open-link/answer", openLinkProxy, changed); response.Code == http.StatusOK {
		t.Fatal("changed id succeeded")
	}
	f.now = f.now.Add(signoffLifetime)
	if response := f.answer(t, issued); response.Code == http.StatusOK {
		t.Fatal("expired challenge succeeded")
	}
	if f.keyReads.Load() != 0 || f.ownerReads.Load() != 0 {
		t.Fatalf("invalid challenges read keys %d times and owner lists %d times", f.keyReads.Load(), f.ownerReads.Load())
	}
}

// Review finding: reading expiry before the replay lock let a waiting answer outlive its challenge.
func TestOpenLinkExpiryCheckedAfterReplayLock(t *testing.T) {
	f := newOpenLinkFixture(t)
	body := f.answerBody(t, f.issue(t))
	nowRead := make(chan struct{})
	var once sync.Once
	f.live.Now = func() time.Time {
		once.Do(func() { close(nowRead) })
		return f.now
	}
	f.live.openLinkMu.Lock()
	started := make(chan struct{})
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		close(started)
		response <- f.request(http.MethodPost, "/open-link/answer", openLinkProxy, body)
	}()
	<-started
	select {
	case <-nowRead:
	case <-time.After(100 * time.Millisecond):
	}
	f.now = f.now.Add(signoffLifetime)
	f.live.openLinkMu.Unlock()
	if got := <-response; got.Code != http.StatusForbidden || strings.Contains(got.Body.String(), "read-token") {
		t.Fatalf("expired waiting answer HTTP %d body=%q", got.Code, got.Body.String())
	}
}

// Review finding: an oversized signed answer must stop before key and owner-list reads.
func TestOpenLinkOversizedBodiesDoNotReadKeys(t *testing.T) {
	t.Run("challenge", func(t *testing.T) {
		f := newOpenLinkFixture(t)
		body := append([]byte(`{"id":""}`), bytes.Repeat([]byte(" "), answerRequestMaxBytes)...)
		response := f.request(http.MethodPost, "/open-link/challenge", openLinkProxy, body)
		if response.Code == http.StatusOK || f.keyReads.Load() != 0 {
			t.Fatalf("HTTP %d key reads=%d", response.Code, f.keyReads.Load())
		}
	})
	t.Run("answer", func(t *testing.T) {
		f := newOpenLinkFixture(t)
		body := f.answerBody(t, f.issueID(t, "request-id"))
		body = append(body, bytes.Repeat([]byte(" "), answerRequestMaxBytes)...)
		response := f.request(http.MethodPost, "/open-link/answer", openLinkProxy, body)
		if response.Code == http.StatusOK || f.keyReads.Load() != 0 || f.ownerReads.Load() != 0 {
			t.Fatalf("HTTP %d key reads=%d owner reads=%d", response.Code, f.keyReads.Load(), f.ownerReads.Load())
		}
	})
}

// Review finding: owner-list reads must run after the replay lock is released.
func TestOpenLinkOwnerListOutsideLock(t *testing.T) {
	f := newOpenLinkFixture(t)
	f.live.OwnerOpen = func(context.Context) ([]byte, error) {
		f.ownerReads.Add(1)
		if !f.live.openLinkMu.TryLock() {
			t.Error("owner list ran under the open-link lock")
		} else {
			f.live.openLinkMu.Unlock()
		}
		return []byte(`{"coverage":{"complete":true},"requests":[]}`), nil
	}
	if response := f.answer(t, f.issueID(t, "request-id")); response.Code != http.StatusOK {
		t.Fatalf("answer HTTP %d body=%q", response.Code, response.Body.String())
	}
	if f.ownerReads.Load() != 1 {
		t.Fatalf("owner list ran %d times", f.ownerReads.Load())
	}
}

// Review finding: start-only synchronization let a split replay lock pass intermittently.
func TestOpenLinkConcurrentReplay(t *testing.T) {
	f := newOpenLinkFixture(t)
	secondRead := make(chan struct{})
	keys := signoffKeysOf(&f.key, &f.openKey)
	f.live.SetSignoffKeys(func(host string) ([]passkey.Registered, error) {
		if f.keyReads.Add(1) == 2 {
			close(secondRead)
		}
		select {
		case <-secondRead:
		case <-time.After(25 * time.Millisecond):
		}
		return keys(host)
	})
	f.live.model.Inbox.Items = []OwnerItem{{messageKey: "root#request-id"}}
	f.live.OwnerOpen = func(context.Context) ([]byte, error) {
		f.ownerReads.Add(1)
		return []byte(`{"coverage":{"complete":true},"requests":[{"id":"request-id"}]}`), nil
	}
	body := f.answerBody(t, f.issueID(t, "request-id"))
	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 2)
	var ready sync.WaitGroup
	ready.Add(2)
	for range 2 {
		go func() {
			ready.Done()
			<-start
			responses <- f.request(http.MethodPost, "/open-link/answer", openLinkProxy, body)
		}()
	}
	ready.Wait()
	close(start)
	succeeded := 0
	for range 2 {
		if response := <-responses; response.Code == http.StatusOK {
			succeeded++
		}
	}
	if succeeded != 1 || f.keyReads.Load() > 1 || f.ownerReads.Load() > 1 {
		t.Fatalf("successes=%d key reads=%d owner reads=%d", succeeded, f.keyReads.Load(), f.ownerReads.Load())
	}
}

func TestOpenLinkChallengeUsesLengthPrefixedHMAC(t *testing.T) {
	key := []byte("key")
	nonce := []byte("ab")
	issued := time.Date(2026, 12, 30, 12, 0, 0, 123, time.UTC)
	got := openLinkChallenge(key, nonce, issued, "https://c", "d", "ef")
	hash := hmac.New(sha256.New, key)
	_, _ = hash.Write([]byte("amq-board/open-link-v1\x00"))
	fields := [][]byte{nonce, []byte(issued.Format(time.RFC3339Nano)), []byte("https://c"), []byte("d"), []byte("ef")}
	for _, field := range fields {
		if err := binary.Write(hash, binary.BigEndian, uint32(len(field))); err != nil {
			t.Fatal(err)
		}
		_, _ = hash.Write(field)
	}
	if !hmac.Equal(got, hash.Sum(nil)) {
		t.Fatalf("challenge=%x want=%x", got, hash.Sum(nil))
	}
}

// Review finding: a signed one-way answer challenge could replace the open-link HMAC.
func TestOpenLinkRefusesSignedAnswerChallenge(t *testing.T) {
	f := newOpenLinkFixture(t)
	issued := f.issue(t)
	challenge := SignoffChallenge("item", "go", "digest", issued.Nonce)
	clientData, authData, signature := signoffAssertion(f.private, challenge, openLinkProxy, openLinkHost, 0x05)
	body := openLinkAnswerBody(openLinkAnswer{Nonce: issued.Nonce, IssuedAt: issued.IssuedAt,
		Challenge: base64.RawURLEncoding.EncodeToString(challenge), CredentialID: f.openKey.CredentialID,
		ClientData: clientData, Authenticator: authData, Signature: signature})
	response := f.request(http.MethodPost, "/open-link/answer", openLinkProxy, body)
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "challenge invalid") || strings.Contains(response.Body.String(), "read-token") {
		t.Fatalf("answer challenge HTTP %d body=%q", response.Code, response.Body.String())
	}
}

// Review finding: an open-link signature must not authorize the signed-answer path.
func TestSignedAnswerRefusesOpenLinkSignature(t *testing.T) {
	f := newSignoffFixture(t)
	issued := f.issue(t, "go")
	challenge := openLinkChallenge([]byte("0123456789abcdef0123456789abcdef"), []byte(issued.Nonce), f.now, "http://localhost:1234", f.live.RootID, "")
	clientData, authData, signature := signoffAssertion(f.private, challenge, "http://localhost:1234", "localhost", 0x05)
	response := signoffPOST(f.live, "signoff/answer", signoffWire{Action: "answer", Item: "item", Option: "go", Expect: issued.Expect,
		Nonce: issued.Nonce, CredentialID: f.key.CredentialID, ClientData: clientData, Authenticator: authData, Signature: signature}, "localhost:1234", "http://localhost:1234", "write-token")
	if response.Code != http.StatusForbidden || f.count() != 0 {
		t.Fatalf("cross-path signature HTTP %d body=%q submissions=%d", response.Code, response.Body.String(), f.count())
	}
}

func TestOpenLinkAndAnswerChallengesStaySeparate(t *testing.T) {
	f := newOpenLinkFixture(t)
	for range 100 {
		f.issue(t)
	}
	issued := f.issue(t)
	signoff := f.signoffFixture.issue(t, "go")
	if response := f.signoffFixture.answer(signoff, "go", f.key.CredentialID, f.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusOK {
		t.Fatalf("signed answer after open challenges = %d", response.Code)
	}
	openBody := f.answerBody(t, issued)
	var fields map[string]string
	if err := json.Unmarshal(openBody, &fields); err != nil {
		t.Fatal(err)
	}
	fields["nonce"], fields["challenge"] = signoff.Nonce, signoff.Challenge
	crossed, _ := json.Marshal(fields)
	if response := f.request(http.MethodPost, "/open-link/answer", openLinkProxy, crossed); response.Code == http.StatusOK {
		t.Fatal("answer challenge opened the board")
	}
}
