package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/gate"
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
		items, err := board.OpenDialogs(f.dialogDir, now)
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
	f.dialogLive = &board.Live{WriteToken: "fixture-write-authority", Now: f.env.Now, Ctx: t.Context(), Logf: func(string, ...any) {},
		Load:    func() (board.FileConfig, []string) { return board.FileConfig{Board: board.DefaultConfig()}, nil },
		Build:   func(context.Context, board.FileConfig, bool) board.Model { return f.build() },
		Dialogs: f.read, Dialog: ownerDialog(t.Context(), f.boardStore, f.env, openGateApproval, f.ownerRead)}
	f.dialogLive.DialogSignoff = func(model board.Model, q board.AnswerRequest, credentialID string) (board.DialogSignoffBinding, error) {
		return bindDialogSignoff(model, q, credentialID, openGateApproval)
	}
	f.dialogLive.Refresh(t.Context(), false)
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
	binding, err := board.DialogAnswerBinding(q, selected, record.ToolDigest, f.key.CredentialID)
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
	if err != nil || record.Status != actiongate.Pending {
		t.Fatalf("request status = %s, %v", record.Status, err)
	}
}

func TestDialogSignedAllowAndExactReplay(t *testing.T) {
	// Review finding: exact replay must accept the real multiline signed request.
	f := newSignedDialogFixture(t)
	q := f.signedRequest(t)
	result := f.dialogLive.Dialog(t.Context(), q)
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

func TestDialogApprovalRefusalsWriteNothing(t *testing.T) {
	for _, kind := range []string{"missing proof", "owner verified record", "nil opener", "changed request", "binding relaunch", "terminal wins"} {
		t.Run(kind, func(t *testing.T) {
			f := newSignedDialogFixture(t)
			q := f.request("1")
			submit := f.dialogLive.Dialog
			terminal := false
			if kind != "missing proof" && kind != "owner verified record" {
				q = f.signedRequest(t)
			}
			switch kind {
			case "owner verified record":
				// Review finding: typed owner evidence is not dialog approval.
				q.Context = json.RawMessage(`{"owner_verified":{"approved":true}}`)
			case "nil opener":
				submit = ownerDialog(t.Context(), f.boardStore, f.env, nil, f.ownerRead)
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
				// The proof and final write stay inside the hold; only the binding incarnation changes.
				if err := binding.WriteNamed(binding.Binding{Name: f.bindingName, Root: f.route.Path, Target: "claude:signed-dialog", Harness: "claude", NativeSession: "relaunched-session", BoundAt: "2026-12-15T00:00:01Z"}); err != nil {
					t.Fatal(err)
				}
			case "terminal wins":
				if _, err := dialog.Resolve(f.dialogDir, dialog.Resolved{ID: f.dialogID, Outcome: dialog.OutcomeTerminal, By: dialog.ByTerminal, At: f.now}); err != nil {
					t.Fatal(err)
				}
				terminal = true
			}
			if result := submit(t.Context(), q); result.OK {
				t.Fatalf("refusal succeeded: %+v", result)
			}
			requireDialogRefusedWithoutAnswer(t, f, terminal)
		})
	}
}

func TestDialogSignedAllowFakeHookConsumesOneResolution(t *testing.T) {
	f := newSignedDialogFixture(t)
	decision := make(chan string, 1)
	go func() {
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			resolved, found, err := dialog.ReadResolved(f.dialogDir, f.dialogID)
			if err != nil || !found || resolved.Outcome != dialog.OutcomeAllowed {
				continue
			}
			_, _, answer, _, err := dialog.Lookup(f.dialogDir, f.dialogID)
			if err == nil && answer != nil && answer.Option == 1 {
				decision <- gate.Allow
				return
			}
		}
	}()
	if result := f.dialogLive.Dialog(t.Context(), f.signedRequest(t)); !result.OK {
		t.Fatalf("signed Allow = %+v", result)
	}
	select {
	case got := <-decision:
		if got != gate.Allow {
			t.Fatalf("fake hook decision = %s", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("fake hook did not consume the signed resolution")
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
