package actiongate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
)

func TestRequestRecordsCanonicalQueueOwnerTuple(t *testing.T) {
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "fleet"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "fleet")
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	scope, err := QueueRootScope(base, "fleet")
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(root, scope)
	auth, err := s.Prepare(classified("tool-owner-tuple"), testTime)
	if err != nil || auth.Decision != gate.Ask {
		t.Fatalf("queue preparation = %+v, %v", auth, err)
	}
	r, err := s.View(auth.RequestID, testTime)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	if r.BaseRoot != canonical || r.QueueSession != "fleet" || r.Actor != "seat" || r.HarnessSession != "session-1" {
		t.Fatalf("owner tuple = %+v", r)
	}
	state, err := load(s.root)
	if err != nil {
		t.Fatal(err)
	}
	if a := state.attempt(auth.AttemptID); a == nil || a.BaseRoot != canonical || a.QueueSession != "fleet" || a.Actor != "seat" || a.HarnessSession != "session-1" ||
		r.Fingerprint != a.Fingerprint {
		t.Fatalf("audit tuple = %+v", a)
	}
	changed := *s
	changed.scope = RootScope{BaseRoot: scope.BaseRoot, QueueSession: "another"}
	_, fp, err := Fingerprint(classified("tool-owner-tuple").Policy, "seat", changed.scope, classified("tool-owner-tuple").Facts)
	if err != nil || fp == r.Fingerprint {
		t.Fatalf("queue scope is not in the fingerprint: first=%q second=%q err=%v", r.Fingerprint, fp, err)
	}
}

func TestNativeStorageDoesNotImplyQueueMembership(t *testing.T) {
	base := t.TempDir()
	nativeRoot, err := gateconfig.OpenNativeRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = nativeRoot.Close() })
	s := NewStore(nativeRoot, RootScope{})
	call := classified("tool-native-scope")
	auth, err := NewEngine(s, "native").Authorize(call, testTime)
	if err != nil || auth.Decision != gate.Ask {
		t.Fatalf("native preparation = %+v, %v", auth, err)
	}
	r, err := s.View(auth.RequestID, testTime)
	if err != nil || r.BaseRoot != "" || r.QueueSession != "" || r.Actor != "native" || r.HarnessSession != "session-1" {
		t.Fatalf("native tuple = %+v, %v", r, err)
	}
}

func TestWrongQueueScopeDeniesApproval(t *testing.T) {
	base := t.TempDir()
	other := t.TempDir()
	identity, err := fsq.SnapshotDeliveryRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(base, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	scope, err := QueueRootScope(other, "")
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(root, scope)
	if _, err := s.Prepare(classified("tool-wrong-root"), testTime); err == nil {
		t.Fatal("mismatched queue scope reserved an approval")
	}
	if _, err := os.Stat(filepath.Join(base, statePath)); !os.IsNotExist(err) {
		t.Fatalf("mismatched queue scope wrote state: %v", err)
	}
}
