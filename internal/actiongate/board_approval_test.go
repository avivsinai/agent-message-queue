package actiongate

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func boardApprovalProof(t *testing.T, store *Store, id string, call Call, receipt, signedDigest string) BoardSignoff {
	t.Helper()
	seed := sha256.Sum256([]byte("actiongate board approval test"))
	private := ed25519.NewKeyFromSeed(seed[:])
	der, err := x509.MarshalPKIXPublicKey(private.Public())
	if err != nil {
		t.Fatal(err)
	}
	key := passkey.Key{CredentialID: "board-credential", SPKI: base64.RawURLEncoding.EncodeToString(der), Alg: -8, RPID: "localhost", Origin: "http://localhost:1234"}
	challenge := []byte("exact board action challenge")
	client := []byte(`{"type":"webauthn.get","challenge":"` + base64.RawURLEncoding.EncodeToString(challenge) + `","origin":"` + key.Origin + `","crossOrigin":false}`)
	rp := sha256.Sum256([]byte(key.RPID))
	auth := append(rp[:], 0x05)
	auth = binary.BigEndian.AppendUint32(auth, 0)
	clientSum := sha256.Sum256(client)
	signed := append(append([]byte(nil), auth...), clientSum[:]...)
	proof, err := passkey.VerifyBoardSignoff(key, challenge, func(origin string) bool { return origin == key.Origin },
		base64.RawURLEncoding.EncodeToString(auth), base64.RawURLEncoding.EncodeToString(client),
		base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, signed)), id, call.ToolCallID, receipt, signedDigest, boardToolDigest(t, store, id, testTime))
	if err != nil {
		t.Fatal(err)
	}
	return proof
}

func TestRecordBoardApprovalPrivateBeforeStateAndExactReplay(t *testing.T) {
	store, call, id, dir := pendingBoardRequest(t, false)
	proof := boardApprovalProof(t, store, id, call, "board-approval-receipt", strings.Repeat("1", 64))
	// Private proof must precede owner state and visible resolution.
	if err := os.Chmod(filepath.Join(dir, "decisions"), 0o500); err != nil {
		t.Fatal(err)
	}
	auth, err := store.RecordBoardApproval(id, call.ToolCallID, proof, testTime.Add(2*time.Second))
	if err == nil || auth.Decision != gate.Deny {
		t.Fatalf("blocked private write = %+v, %v", auth, err)
	}
	request, err := store.View(id, testTime.Add(2*time.Second))
	if err != nil || request.Status != Pending {
		t.Fatalf("blocked private write changed state = %+v, %v", request, err)
	}
	_, _, _, visible, err := dialog.Lookup(dir, request.DialogID)
	if err != nil || visible != nil {
		t.Fatalf("blocked private write published = %+v, %v", visible, err)
	}
	if err := os.Chmod(filepath.Join(dir, "decisions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "resolved"), 0o500); err != nil {
		t.Fatal(err)
	}
	blocked, blockedErr := store.RecordBoardApproval(id, call.ToolCallID, proof, testTime.Add(3*time.Second))
	if err := os.Chmod(filepath.Join(dir, "resolved"), 0o700); err != nil {
		t.Fatal(err)
	}
	if blockedErr == nil || blocked.Decision != gate.Deny {
		t.Fatalf("blocked visible publish = %+v, %v", blocked, blockedErr)
	}
	request, err = store.View(id, testTime.Add(3*time.Second))
	if err != nil || request.Status != Pending {
		t.Fatalf("blocked visible publish changed state = %+v, %v", request, err)
	}
	privateOnly, privateErr := store.ResolveOwnerPrivate(id, call.ToolCallID, testTime.Add(3*time.Second))
	if privateOnly.Decision == gate.Allow {
		t.Fatalf("private-only resolution after rollback = %+v, %v", privateOnly, privateErr)
	}
	first, err := store.RecordBoardApproval(id, call.ToolCallID, proof, testTime.Add(4*time.Second))
	if err != nil || first.Decision != gate.Allow {
		t.Fatalf("approval = %+v, %v", first, err)
	}
	request, err = store.View(id, testTime.Add(4*time.Second))
	if err != nil || request.Status != Approved || request.EvidenceChannel != "board" || request.OwnerProofBy != dialog.ByBoard || request.OwnerChannel != "board" || !request.PrivateDecision {
		t.Fatalf("board approval state = %+v, %v", request, err)
	}
	_, _, answer, visible, err := dialog.Lookup(dir, request.DialogID)
	if err != nil || answer == nil || visible == nil || visible.Outcome != dialog.OutcomeAllowed {
		t.Fatalf("board approval evidence = %+v %+v, %v", answer, visible, err)
	}
	if answer.Event != strings.Repeat("1", 64) || answer.DocumentDigest != boardApprovalProofDigest(request.DialogBinding, request.DialogID, id, call.ToolCallID, "board-approval-receipt", request.ToolDigest, request.OwnerKeyDigest) {
		t.Fatalf("approval digest bindings = %+v", answer)
	}
	// Exact replay is read-only and returns the original reservation.
	rootBefore := actionGateTreeDigest(t, store.root.Base())
	dialogBefore := actionGateTreeDigest(t, dir)
	replayed, err := store.RecordBoardApproval(id, call.ToolCallID, proof, testTime.Add(5*time.Second))
	if !replayed.Replayed {
		t.Fatal("exact replay did not report its read-only result")
	}
	replayed.Replayed = false
	if err != nil || !reflect.DeepEqual(replayed, first) {
		t.Fatalf("exact replay = %+v, %v; first = %+v", replayed, err, first)
	}
	resolved, err := store.ResolveOwner(id, call.ToolCallID, testTime.Add(5*time.Second))
	if err != nil || !reflect.DeepEqual(resolved, first) {
		t.Fatalf("resolver replay = %+v, %v; first = %+v", resolved, err, first)
	}
	if actionGateTreeDigest(t, store.root.Base()) != rootBefore || actionGateTreeDigest(t, dir) != dialogBefore {
		t.Fatal("exact replay wrote new evidence")
	}
	private, found, err := dialog.ReadOwnerDecision(dir, request.DialogID)
	if err != nil || !found {
		t.Fatalf("read private proof = %v, %v", found, err)
	}
	private.Outcome = dialog.OutcomeDenied
	corrupt, err := json.Marshal(private)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "decisions", request.DialogID+".json"), corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordBoardApproval(id, call.ToolCallID, proof, testTime.Add(6*time.Second)); err == nil {
		t.Fatal("replay with corrupt private proof succeeded")
	}
}

// Bead agent-message-queue-e4lw.1 review finding: approval evidence must use a fresh post-lock clock.
func TestRecordBoardApprovalPostLockClockSetsEvidence(t *testing.T) {
	store, call, id, dir := pendingBoardRequest(t, false)
	proof := boardApprovalProof(t, store, id, call, "board-approval-receipt", strings.Repeat("1", 64))
	fresh := testTime.Add(4 * time.Second)
	auth, err := store.RecordBoardApproval(id, call.ToolCallID, proof, testTime.Add(2*time.Second), func() (time.Time, error) {
		return fresh, nil
	})
	if err != nil || auth.Decision != gate.Allow {
		t.Fatalf("post-lock approval = %+v, %v", auth, err)
	}
	request, err := store.View(id, fresh)
	if err != nil {
		t.Fatal(err)
	}
	_, _, answer, visible, err := dialog.Lookup(dir, request.DialogID)
	if err != nil || answer == nil || visible == nil || !answer.At.Equal(fresh) || !visible.At.Equal(fresh) {
		t.Fatalf("post-lock evidence time = %+v %+v, want %s (%v)", answer, visible, fresh, err)
	}
	private, found, err := dialog.ReadOwnerDecision(dir, request.DialogID)
	if err != nil || !found || !private.At.Equal(fresh) {
		t.Fatalf("post-lock private time = %+v, %t, %v", private, found, err)
	}
}

// Bead agent-message-queue-e4lw.1 review finding: expiry during the actiongate lock wait must not write approval evidence.
func TestRecordBoardApprovalPostLockClockExpiresRequest(t *testing.T) {
	store, call, id, dir := pendingBoardRequest(t, false)
	proof := boardApprovalProof(t, store, id, call, "board-approval-receipt", strings.Repeat("1", 64))
	request, err := store.View(id, testTime)
	if err != nil {
		t.Fatal(err)
	}
	beforeDialog := actionGateTreeDigest(t, dir)
	auth, err := store.RecordBoardApproval(id, call.ToolCallID, proof, testTime.Add(2*time.Second), func() (time.Time, error) {
		return request.ExpiresAt, nil
	})
	if !errors.Is(err, ErrBoardDecisionConflict) || auth.Decision != gate.Deny {
		t.Fatalf("expired post-lock approval = %+v, %v", auth, err)
	}
	expired, viewErr := store.View(id, request.ExpiresAt)
	if viewErr != nil || expired.Status != Expired {
		t.Fatalf("post-lock request expiry = %+v, %v", expired, viewErr)
	}
	_, _, answer, visible, lookupErr := dialog.Lookup(dir, request.DialogID)
	if lookupErr != nil || answer != nil || visible != nil {
		t.Fatalf("expired post-lock approval wrote evidence: %+v %+v, %v", answer, visible, lookupErr)
	}
	_, found, privateErr := dialog.ReadOwnerDecision(dir, request.DialogID)
	if privateErr != nil || found {
		t.Fatalf("expired post-lock approval wrote private proof: %t, %v", found, privateErr)
	}
	if actionGateTreeDigest(t, dir) != beforeDialog {
		t.Fatal("expired post-lock approval changed dialog evidence")
	}
}

func TestBoardApprovalOwnerKeyStateCannotRewriteProof(t *testing.T) {
	store, call, id, _ := pendingBoardRequest(t, false)
	proof := boardApprovalProof(t, store, id, call, "board-approval-receipt", strings.Repeat("1", 64))
	if _, err := store.RecordBoardApproval(id, call.ToolCallID, proof, testTime.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	state, err := load(store.root)
	if err != nil {
		t.Fatal(err)
	}
	request := state.Requests[id]
	request.OwnerKeyDigest = strings.Repeat("2", 64)
	state.Requests[id] = request
	if err := state.save(store.root); err != nil {
		t.Fatal(err)
	}
	auth, resolveErr := store.ResolveOwner(id, call.ToolCallID, testTime.Add(3*time.Second))
	if auth.Decision == gate.Allow {
		t.Fatalf("owner-key state rewrite = %+v, %v", auth, resolveErr)
	}
}

func TestRecordBoardApprovalConcurrentReplay(t *testing.T) {
	store, call, id, dir := pendingBoardRequest(t, false)
	proof := boardApprovalProof(t, store, id, call, "board-approval-receipt", strings.Repeat("1", 64))
	// Concurrent consumers produce one answer and one private decision.
	start := make(chan struct{})
	results := make([]Authorization, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for index := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[index], errs[index] = store.RecordBoardApproval(id, call.ToolCallID, proof, testTime.Add(2*time.Second))
		}()
	}
	close(start)
	wg.Wait()
	replays := 0
	for index := range results {
		if results[index].Replayed {
			replays++
		}
		results[index].Replayed = false
		if errs[index] != nil || results[index].Decision != gate.Allow || !reflect.DeepEqual(results[index], results[0]) {
			t.Fatalf("concurrent result %d = %+v, %v", index, results[index], errs[index])
		}
	}
	if replays != 1 {
		t.Fatalf("concurrent replay reports = %d, want 1", replays)
	}
	request, err := store.View(id, testTime.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	for _, subdirectory := range []string{"answers", "decisions", "resolved"} {
		files, err := filepath.Glob(filepath.Join(dir, subdirectory, "*.json"))
		if err != nil || len(files) != 1 {
			t.Fatalf("%s files = %v, %v", subdirectory, files, err)
		}
	}
	private, found, err := dialog.ReadOwnerDecision(dir, request.DialogID)
	if err != nil || !found || private.Outcome != dialog.OutcomeAllowed {
		t.Fatalf("private approval = %+v, %t, %v", private, found, err)
	}
}

func TestRecordBoardApprovalSignoffCannotApproveAnotherRequest(t *testing.T) {
	store, call, id, dir := pendingBoardRequest(t, false)
	secondCall := call
	secondCall.Facts.Session = "session-2"
	second, err := store.Prepare(secondCall, testTime.Add(time.Second))
	if err != nil || second.Decision != gate.Ask {
		t.Fatalf("second request = %+v, %v", second, err)
	}
	secondDir, err := dialog.DirFor("other-board-binding")
	if err != nil {
		t.Fatal(err)
	}
	secondRequest := dialog.Request{ID: dialog.NewID(), Harness: secondCall.Facts.Harness, Session: secondCall.Facts.Session,
		Tool: secondCall.Facts.ToolName, ApprovalRequest: second.RequestID, ToolCallID: secondCall.ToolCallID,
		Text: "Review exact tool input", OpenedAt: testTime.Add(time.Second), Complete: true,
		Options: []dialog.Option{{N: 1, Value: "allow", Label: "Allow once", Scope: dialog.ScopeOnce}, {N: 3, Value: "deny", Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}}
	if err := dialog.Open(secondDir, secondRequest); err != nil {
		t.Fatal(err)
	}
	if err := store.BindDialog(second.RequestID, secondCall.ToolCallID, "other-board-binding", secondRequest, secondCall.Facts.ToolInput, testTime.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	proof := boardApprovalProof(t, store, id, call, "board-approval-receipt", strings.Repeat("1", 64))
	if _, err := store.RecordBoardApproval(id, call.ToolCallID, proof, testTime.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	rootBefore := actionGateTreeDigest(t, store.root.Base())
	dialogBefore := actionGateTreeDigest(t, dir)
	secondDialogBefore := actionGateTreeDigest(t, secondDir)
	// A signoff cannot approve another request that uses the same tool-call ID.
	auth, err := store.RecordBoardApproval(second.RequestID, secondCall.ToolCallID, proof, testTime.Add(3*time.Second))
	if err == nil || auth.Decision != gate.Deny {
		t.Fatalf("cross-request approval = %+v, %v", auth, err)
	}
	if actionGateTreeDigest(t, store.root.Base()) != rootBefore || actionGateTreeDigest(t, dir) != dialogBefore || actionGateTreeDigest(t, secondDir) != secondDialogBefore {
		t.Fatal("cross-request approval wrote evidence")
	}
}

func TestRecordBoardApprovalSignedDigestCannotBindAnotherDialog(t *testing.T) {
	store, call, id, dir := pendingBoardRequest(t, false)
	secondCall := call
	secondCall.ToolCallID = "tool-2"
	secondCall.Facts.Session = "session-2"
	second, err := store.Prepare(secondCall, testTime.Add(time.Second))
	if err != nil || second.Decision != gate.Ask {
		t.Fatalf("second request = %+v, %v", second, err)
	}
	boardDialog(t, store, secondCall, second.RequestID, false)
	firstProof := boardApprovalProof(t, store, id, call, "board-approval-receipt", strings.Repeat("1", 64))
	if _, err := store.RecordBoardApproval(id, call.ToolCallID, firstProof, testTime.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	secondProof := boardApprovalProof(t, store, second.RequestID, secondCall, "board-approval-receipt", strings.Repeat("1", 64))
	rootBefore := actionGateTreeDigest(t, store.root.Base())
	dialogBefore := actionGateTreeDigest(t, dir)
	// A correctly bound signoff cannot reuse a signed digest bound to another dialog.
	auth, err := store.RecordBoardApproval(second.RequestID, secondCall.ToolCallID, secondProof, testTime.Add(4*time.Second))
	if err == nil || auth.Decision != gate.Deny {
		t.Fatalf("reused signed digest = %+v, %v", auth, err)
	}
	if actionGateTreeDigest(t, store.root.Base()) != rootBefore || actionGateTreeDigest(t, dir) != dialogBefore {
		t.Fatal("reused signed digest wrote evidence")
	}
}

func TestRecordBoardApprovalConflictsWriteNothing(t *testing.T) {
	t.Run("changed signed digest", func(t *testing.T) {
		store, call, id, dir := pendingBoardRequest(t, false)
		proof := boardApprovalProof(t, store, id, call, "board-approval-receipt", strings.Repeat("1", 64))
		if _, err := store.RecordBoardApproval(id, call.ToolCallID, proof, testTime.Add(2*time.Second)); err != nil {
			t.Fatal(err)
		}
		rootBefore := actionGateTreeDigest(t, store.root.Base())
		dialogBefore := actionGateTreeDigest(t, dir)
		changed := boardApprovalProof(t, store, id, call, "board-approval-receipt", strings.Repeat("2", 64))
		auth, err := store.RecordBoardApproval(id, call.ToolCallID, changed, testTime.Add(3*time.Second))
		// Conflicting evidence after approval is a read-only typed conflict.
		if !errors.Is(err, ErrBoardDecisionConflict) || auth.Decision != gate.Deny {
			t.Fatalf("changed signed digest = %+v, %v", auth, err)
		}
		if actionGateTreeDigest(t, store.root.Base()) != rootBefore || actionGateTreeDigest(t, dir) != dialogBefore {
			t.Fatal("conflicting approval wrote evidence")
		}
	})
	t.Run("terminal answer won", func(t *testing.T) {
		store, call, id, dir := pendingBoardRequest(t, false)
		if found, err := store.FailStartedNativeTool(call.toolIdentity(), testTime.Add(time.Second)); err != nil || !found {
			t.Fatalf("terminal decision = %t, %v", found, err)
		}
		proof := boardApprovalProof(t, store, id, call, "board-approval-receipt", strings.Repeat("1", 64))
		rootBefore := actionGateTreeDigest(t, store.root.Base())
		dialogBefore := actionGateTreeDigest(t, dir)
		auth, err := store.RecordBoardApproval(id, call.ToolCallID, proof, testTime.Add(2*time.Second))
		if !errors.Is(err, ErrBoardDecisionConflict) || auth.Decision != gate.Deny {
			t.Fatalf("terminal conflict = %+v, %v", auth, err)
		}
		if actionGateTreeDigest(t, store.root.Base()) != rootBefore || actionGateTreeDigest(t, dir) != dialogBefore {
			t.Fatal("terminal conflict wrote board evidence")
		}
	})
	t.Run("external approval refused", func(t *testing.T) {
		store, call, id, dir := pendingExternalBoardRequest(t)
		proof := boardApprovalProof(t, store, id, call, "board-approval-receipt", strings.Repeat("1", 64))
		rootBefore := actionGateTreeDigest(t, store.root.Base())
		dialogBefore := actionGateTreeDigest(t, dir)
		auth, err := store.RecordBoardApproval(id, call.ToolCallID, proof, testTime.Add(2*time.Second))
		if err == nil || auth.Decision != gate.Deny {
			t.Fatalf("external approval = %+v, %v", auth, err)
		}
		if actionGateTreeDigest(t, store.root.Base()) != rootBefore || actionGateTreeDigest(t, dir) != dialogBefore {
			t.Fatal("external refusal wrote board evidence")
		}
	})
	t.Run("zero proof refused", func(t *testing.T) {
		store, call, id, dir := pendingBoardRequest(t, false)
		rootBefore := actionGateTreeDigest(t, store.root.Base())
		dialogBefore := actionGateTreeDigest(t, dir)
		auth, err := store.RecordBoardApproval(id, call.ToolCallID, BoardSignoff{}, testTime.Add(2*time.Second))
		if err == nil || auth.Decision != gate.Deny {
			t.Fatalf("zero proof = %+v, %v", auth, err)
		}
		if actionGateTreeDigest(t, store.root.Base()) != rootBefore || actionGateTreeDigest(t, dir) != dialogBefore {
			t.Fatal("zero proof wrote board evidence")
		}
	})
}
