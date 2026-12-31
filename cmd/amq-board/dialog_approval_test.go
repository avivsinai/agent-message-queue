package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

type signedDialogFixture struct {
	gateHTTPFixture
	dialogLive *board.Live
	read       dialogCardReader
	ownerRead  dialogCardReader
	build      func() board.Model
	route      *board.ToolApprovalRoute
	key        passkey.Key
	private    ed25519.PrivateKey
}

func newSignedDialogFixture(t *testing.T) *signedDialogFixture {
	t.Helper()
	base := newGateHTTPFixture(t)
	t.Cleanup(base.close)
	f := &signedDialogFixture{gateHTTPFixture: base, route: &base.route}
	if err := binding.WriteNamed(binding.Binding{Name: f.bindingName, Root: f.route.Path, Target: "claude:signed-dialog", Harness: "claude", NativeSession: f.call.Facts.Session, BoundAt: "2026-12-15T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	seed := sha256.Sum256([]byte("signed dialog fixture"))
	f.private = ed25519.NewKeyFromSeed(seed[:])
	der, err := x509.MarshalPKIXPublicKey(f.private.Public())
	if err != nil {
		t.Fatal(err)
	}
	f.key = passkey.Key{CredentialID: "dialog-credential", SPKI: base64.RawURLEncoding.EncodeToString(der), Alg: -8, RPID: "localhost"}
	f.read = func(_ context.Context, model *board.Model, now time.Time) error {
		items, _, err := board.OpenDialogs(f.dialogDir, now)
		if err != nil {
			return err
		}
		nativeRoute, _, err := dialog.ReadBoardBinding(f.bindingName)
		if err != nil {
			return err
		}
		for i := range items {
			items[i].Binding, items[i].Route = f.bindingName, nativeRoute
		}
		board.AttachDialogs(model, items)
		return nil
	}
	f.ownerRead = func(_ context.Context, model *board.Model, now time.Time) error {
		record, err := f.store.View(f.id, now)
		if err != nil {
			return err
		}
		records := board.CanonicalToolApprovals([]actiongate.Request{record})
		records[0].Route = f.route
		set := board.ReadToolApprovals(func(time.Time) ([]board.ToolApproval, error) { return records, nil }, now)
		board.AttachToolApprovals(model, set)
		return f.read(t.Context(), model, now)
	}
	f.build = func() board.Model {
		state, err := f.boardStore.ReadContext(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		model := state.Project(board.DefaultConfig(), f.now, "test")
		if err := f.ownerRead(t.Context(), &model, f.now); err != nil {
			t.Fatal(err)
		}
		return model
	}
	f.env.Now = func() time.Time { return f.now }
	f.dialogLive = &board.Live{WriteToken: "fixture-write-authority", Now: f.env.Now, Ctx: t.Context(), Logf: func(string, ...any) {},
		Load:    func() (board.FileConfig, []string) { return board.FileConfig{Board: board.DefaultConfig()}, nil },
		Build:   func(context.Context, board.FileConfig) board.Model { return f.build() },
		Dialogs: f.read, Dialog: ownerDialog(t.Context(), f.boardStore, f.env, openGateApproval, f.ownerRead)}
	f.dialogLive.SetSignoffKeys(func(host string) ([]passkey.Registered, error) {
		return []passkey.Registered{passkey.Register("laptop", f.key, f.now)}, nil
	})
	f.dialogLive.DialogSignoff = func(model board.Model, q board.AnswerRequest) (board.DialogSignoffBinding, error) {
		return bindDialogSignoff(model, q, openGateApproval)
	}
	f.dialogLive.Refresh(t.Context())
	return f
}

func (f *signedDialogFixture) request(option string) board.AnswerRequest {
	selected, _ := board.SelectDialog(f.build(), "agent-dialog/"+f.dialogID)
	return board.AnswerRequest{Action: board.ActionDialogAnswer, Item: "agent-dialog/" + f.dialogID, Option: option, Expect: selected.Digest}
}

func (f *signedDialogFixture) signedRequest(t *testing.T) board.AnswerRequest {
	t.Helper()
	q := f.request("1")
	model := f.build()
	selected, ok := board.SelectDialog(model, q.Item)
	if !ok {
		t.Fatalf("gated dialog is not selectable: items=%+v approvals=%+v", model.Inbox.Items, model.ToolApprovals)
	}
	record, err := f.store.View(f.id, f.now)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := board.DialogAnswerBinding(q, selected, record.ToolDigest)
	if err != nil {
		t.Fatal(err)
	}
	challenge := board.SignoffChallenge(q.Item, q.Option, binding.Digest, "0123456789abcdef0123456789abcdef")
	clientData, authData, signature := passkeyTestAssertion(f.private, challenge, "http://localhost:1234")
	proof, err := passkey.VerifyBoardSignoff(f.key, challenge, func(string) bool { return true },
		base64.RawURLEncoding.EncodeToString(authData), base64.RawURLEncoding.EncodeToString(clientData),
		base64.RawURLEncoding.EncodeToString(signature), f.id, f.call.ToolCallID, binding.Digest, binding.Digest, record.ToolDigest)
	if err != nil {
		t.Fatal(err)
	}
	q.SetSignoffProof(binding.Digest, f.key.CredentialID)
	q.SetBoardApproval(proof)
	q.SetSignoffGuard(func(context.Context) error { return nil })
	return q
}

func signedDialogHTTPPost(handler http.Handler, path string, fields map[string]string) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(fields)
	req := httptest.NewRequest(http.MethodPost, "http://localhost:1234/fixture-write-authority/"+path, bytes.NewReader(raw))
	req.Host = "localhost:1234"
	req.Header.Set("Origin", "http://localhost:1234")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AMQ-Write-Token", "fixture-write-authority")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	return response
}

// signedHTTPPost answers through the challenge and the signed answer routes.
func signedHTTPPost(t *testing.T, handler http.Handler, private ed25519.PrivateKey, fields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	response := signedDialogHTTPPost(handler, "signoff/challenge", fields)
	if response.Code != http.StatusOK {
		t.Fatalf("challenge HTTP %d: %s", response.Code, response.Body)
	}
	var issued struct {
		Nonce, Challenge string
		CredentialIDs    []string `json:"credential_ids"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &issued); err != nil {
		t.Fatal(err)
	}
	challenge, err := base64.RawURLEncoding.DecodeString(issued.Challenge)
	if err != nil {
		t.Fatal(err)
	}
	clientData, authData, signature := passkeyTestAssertion(private, challenge, "http://localhost:1234")
	fields["nonce"], fields["credential_id"] = issued.Nonce, issued.CredentialIDs[0]
	fields["client_data_json"] = base64.RawURLEncoding.EncodeToString(clientData)
	fields["authenticator_data"] = base64.RawURLEncoding.EncodeToString(authData)
	fields["signature"] = base64.RawURLEncoding.EncodeToString(signature)
	return signedDialogHTTPPost(handler, "signoff/answer", fields)
}

func (f *signedDialogFixture) signedAllowHTTP(t *testing.T) board.AnswerResult {
	t.Helper()
	q := f.request("1")
	handler := f.dialogLive.Handler("fixture-write-authority", "localhost:1234")
	response := signedHTTPPost(t, handler, f.private, map[string]string{"action": q.Action, "item": q.Item, "option": q.Option, "expect": q.Expect})
	if response.Code != http.StatusOK {
		t.Fatalf("answer HTTP %d: %s", response.Code, response.Body)
	}
	var result board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func requireDialogRefusedWithoutAnswer(t *testing.T, f *signedDialogFixture, terminal bool) {
	t.Helper()
	_, _, answer, _, err := dialog.Lookup(f.dialogDir, f.dialogID)
	if err != nil || answer != nil {
		t.Fatalf("answer = %+v, %v", answer, err)
	}
	if _, found, err := dialog.ReadOwnerDecision(f.dialogDir, f.dialogID); err != nil || found {
		t.Fatalf("private decision found=%t err=%v", found, err)
	}
	resolved, found, err := dialog.ReadResolved(f.dialogDir, f.dialogID)
	if err != nil || found != terminal || terminal && resolved.Outcome != dialog.OutcomeTerminal {
		t.Fatalf("resolved = %+v found=%t err=%v", resolved, found, err)
	}
	record, err := f.store.View(f.id, f.now)
	wantStatus := actiongate.Pending
	if !f.now.Before(record.ExpiresAt) {
		wantStatus = actiongate.Expired
	}
	if err != nil || record.Status != wantStatus {
		t.Fatalf("request status = %s, want %s, %v", record.Status, wantStatus, err)
	}
}

func TestDialogSignedAllowAndExactReplay(t *testing.T) {
	// Exact replay accepts the real multiline signed request without new writes.
	f := newSignedDialogFixture(t)
	q := f.signedRequest(t)
	result := f.signedAllowHTTP(t)
	if !result.OK {
		t.Fatalf("signed Allow = %+v", result)
	}
	record, err := f.store.View(f.id, f.now)
	if err != nil || record.Status != actiongate.Approved || !record.PrivateDecision {
		t.Fatalf("approved record = %+v, %v", record, err)
	}
	_, _, answer, resolved, err := dialog.Lookup(f.dialogDir, f.dialogID)
	if err != nil || answer == nil || answer.By != dialog.ByBoard || resolved == nil || resolved.Outcome != dialog.OutcomeAllowed {
		t.Fatalf("evidence answer=%+v resolved=%+v err=%v", answer, resolved, err)
	}
	paths := []string{filepath.Join(f.dialogDir, "answers", f.dialogID+".json"), filepath.Join(f.dialogDir, "decisions", f.dialogID+".json"),
		filepath.Join(f.dialogDir, "resolved", f.dialogID+".json"), filepath.Join(f.route.Path, "extensions", "actiongate", "state.json")}
	contents := func() string {
		var out []byte
		for _, path := range paths {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, raw...)
		}
		return string(out)
	}
	before := contents()
	replayed := f.dialogLive.Dialog(t.Context(), q)
	if !replayed.OK || !replayed.Replayed || contents() != before {
		t.Fatalf("exact replay = %+v", replayed)
	}
}

// Bead agent-message-queue-e4lw.1 review finding: the final-key-wait rows reproduce expiry after verification.
func TestDialogApprovalRefusalsWriteNothing(t *testing.T) {
	for _, kind := range []string{"missing proof", "owner verified record", "changed request", "binding relaunch", "non-deny choice", "expired at commit", "expired during final key wait", "request expires during final key wait"} {
		t.Run(kind, func(t *testing.T) {
			f := newSignedDialogFixture(t)
			q := f.request("1")
			if kind != "missing proof" && kind != "owner verified record" && kind != "non-deny choice" {
				q = f.signedRequest(t)
			}
			switch kind {
			case "owner verified record":
				q.Context = json.RawMessage(`{"owner_verified":{"approved":true}}`)
			case "changed request":
				_, request, _, _, err := dialog.Lookup(f.dialogDir, f.dialogID)
				if err != nil {
					t.Fatal(err)
				}
				request.Text = "changed after verification"
				raw, _ := json.Marshal(request)
				if err := os.WriteFile(filepath.Join(f.dialogDir, "requests", f.dialogID+".json"), raw, 0o600); err != nil {
					t.Fatal(err)
				}
			case "binding relaunch":
				// Only the binding incarnation changes.
				if err := binding.WriteNamed(binding.Binding{Name: f.bindingName, Root: f.route.Path, Target: "claude:signed-dialog", Harness: "claude", NativeSession: "relaunched-session", BoundAt: "2026-12-15T00:00:01Z"}); err != nil {
					t.Fatal(err)
				}
			case "non-deny choice":
				q = f.request("2")
			case "expired at commit":
				q.SetSignoffDeadline(f.now)
			case "expired during final key wait":
				q.SetSignoffDeadline(f.now.Add(time.Second))
				q.SetSignoffGuard(func(context.Context) error {
					f.now = f.now.Add(2 * time.Second)
					return nil
				})
			case "request expires during final key wait":
				record, err := f.store.View(f.id, f.now)
				if err != nil {
					t.Fatal(err)
				}
				q.SetSignoffDeadline(record.ExpiresAt.Add(time.Minute))
				q.SetSignoffGuard(func(context.Context) error {
					f.now = record.ExpiresAt
					return nil
				})
			}
			if result := f.dialogLive.Dialog(t.Context(), q); result.OK {
				t.Fatalf("refusal succeeded: %+v", result)
			}
			requireDialogRefusedWithoutAnswer(t, f, false)
		})
	}
}

func TestDialogIPv4OnlyRenderedDenyRecordsDenial(t *testing.T) {
	// #2792 review: removing Allow left Deny carrying Allow's option number.
	f := newSignedDialogFixture(t)
	f.dialogLive.SignoffReason = board.SignoffIPv4OnlyReason
	f.dialogLive.Refresh(t.Context())
	handler := f.dialogLive.Handler("fixture-write-authority", "localhost:1234")
	pageResponse := httptest.NewRecorder()
	handler.ServeHTTP(pageResponse,
		httptest.NewRequest(http.MethodGet, "http://localhost:1234/fixture-write-authority/", nil))
	if pageResponse.Code != http.StatusOK {
		t.Fatalf("page HTTP %d", pageResponse.Code)
	}
	page := pageResponse.Body.String()
	if strings.Contains(page, `data-dialog-signoff="true"`) || !strings.Contains(page, board.SignoffIPv4OnlyReason) {
		t.Fatal("IPv4-only dialog did not hide Allow and show its terminal remedy")
	}
	digest := regexp.MustCompile(`data-dialog-digest="([^"]+)"`).FindStringSubmatch(page)
	match := regexp.MustCompile(`<button[^>]*data-dialog-deny="([0-9]+)"`).FindStringSubmatch(page)
	if len(digest) != 2 || len(match) != 2 || match[1] != "3" {
		t.Fatalf("rendered dialog digest = %v, Deny value = %v", digest, match)
	}
	response := signedDialogHTTPPost(handler, "actions", map[string]string{
		"action": board.ActionDialogAnswer, "item": "agent-dialog/" + f.dialogID,
		"expect": digest[1], "option": match[1],
	})
	var result board.AnswerResult
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil || !result.OK {
		t.Fatalf("rendered Deny HTTP %d: %+v (%s)", response.Code, result, response.Body)
	}
	record, err := f.store.View(f.id, f.now)
	if err != nil || record.Status != actiongate.Denied {
		t.Fatalf("denied record = %+v, %v", record, err)
	}
}

func TestDialogGatedDenyUsesDenialRecorder(t *testing.T) {
	f := newSignedDialogFixture(t)
	result := f.dialogLive.Dialog(t.Context(), f.request("3"))
	if !result.OK {
		t.Fatalf("Deny = %+v", result)
	}
	record, err := f.store.View(f.id, f.now)
	if err != nil || record.Status != actiongate.Denied {
		t.Fatalf("denied record = %+v, %v", record, err)
	}
	_, _, answer, resolved, err := dialog.Lookup(f.dialogDir, f.dialogID)
	if err != nil || answer == nil || resolved == nil || resolved.Outcome != dialog.OutcomeDenied {
		t.Fatalf("denial evidence answer=%+v resolved=%+v err=%v", answer, resolved, err)
	}
}
