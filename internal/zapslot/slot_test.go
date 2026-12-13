//go:build darwin || linux

package zapslot

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

func newSlot(t *testing.T) Slot {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "root")
	workspace := filepath.Join(base, "workspace")
	for _, path := range []string{root, workspace, filepath.Join(base, "control")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	identity, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	return Slot{Version: 1, Env: "project-a", Root: root, RootIdentity: identity, Workspace: workspace,
		Control: filepath.Join(base, "control"), PeerHostID: "hosta",
		Incarnation: "0123456789abcdef0123456789abcdef", Created: time.Now().UTC()}
}

func TestSlotLifecycle(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newSlot(t)
	if err := Add(s); err != nil {
		t.Fatal(err)
	}
	got, err := Load(s.Env)
	if err != nil || got.Root != s.Root || got.Workspace != s.Workspace {
		t.Fatalf("load: %+v, %v", got, err)
	}
	s.RootIdentity = "not-the-identity"
	if err := Add(s); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate add: %v", err)
	}
	listed, err := List()
	if err != nil || len(listed) != 1 {
		t.Fatalf("list: %v, %v", listed, err)
	}
	if err := Remove(s.Env); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Root, "meta", zapgate.MarkerName)); err != nil {
		t.Fatalf("binding was not retained: %v", err)
	}
}

func TestSlotInterruptedPublication(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newSlot(t)
	for _, dir := range []string{filepath.Join(s.Root, "meta"), s.Control} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	marker := mustJSON(t, zapgate.Marker{Env: s.Env, Incarnation: s.Incarnation, Control: s.Control, RootPath: s.Root, RootToken: s.RootIdentity})
	if err := os.WriteFile(zapgate.BindingPath(s.Root), marker, 0600); err != nil {
		t.Fatal(err)
	}
	gate := mustJSON(t, zapgate.Gate{State: zapgate.StateOpen, Env: s.Env, Incarnation: s.Incarnation})
	if err := os.WriteFile(filepath.Join(s.Control, zapgate.GateName), gate, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := fsq.WriteStateFile(s.Control, SlotFilename, mustJSON(t, s), 0600); err != nil {
		t.Fatal(err)
	}
	retry := s
	retry.Incarnation = strings.Repeat("f", 32)
	retry.Created = s.Created.Add(time.Hour)
	if err := Add(retry); err != nil {
		t.Fatalf("resume interrupted publication with CLI-generated identity: %v", err)
	}
	loaded, err := Load(s.Env)
	if err != nil || loaded != s {
		t.Fatalf("recovered slot = %+v, %v; stored = %+v", loaded, err, s)
	}
	if err := Add(s); !errors.Is(err, ErrExists) {
		t.Fatalf("published add = %v, want %v", err, ErrExists)
	}
}

func TestSlotSharedControlCannotOverwrite(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	first, second := newSlot(t), newSlot(t)
	second.Env, second.Control = "other", first.Control
	if err := Add(first); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(first.Control, SlotFilename))
	if err != nil {
		t.Fatal(err)
	}
	if err := Add(second); err == nil || !strings.Contains(err.Error(), "control already has a gate") {
		t.Fatalf("shared control = %v, want existing-gate refusal", err)
	}
	after, err := os.ReadFile(filepath.Join(first.Control, SlotFilename))
	if err != nil || string(after) != string(before) {
		t.Fatalf("first slot overwritten: %v", err)
	}
	loaded, err := Load(first.Env)
	if err != nil || loaded != first {
		t.Fatalf("first registration = %+v, %v", loaded, err)
	}
}

func TestSlotAddSerializesEnvironment(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	a, b := newSlot(t), newSlot(t)
	b.Env = a.Env
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, s := range []Slot{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- Add(s)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	var succeeded, exists int
	for err := range errs {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrExists):
			exists++
		default:
			t.Errorf("concurrent add: %v", err)
		}
	}
	if succeeded != 1 || exists != 1 {
		t.Fatalf("success=%d exists=%d, want one each", succeeded, exists)
	}
	bound := 0
	for _, s := range []Slot{a, b} {
		if _, present, err := zapgate.LoadMarker(s.Root); err != nil {
			t.Fatal(err)
		} else if present {
			bound++
		}
	}
	if bound != 1 {
		t.Fatalf("bound roots=%d, want 1", bound)
	}
}

func TestSlotRemoveChecksPendingJournal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newSlot(t)
	if err := Add(s); err != nil {
		t.Fatal(err)
	}
	tx := "0123456789abcdef0123456789abcdef"
	h := zaptx.Hello{Proto: 1, Tx: tx, Env: s.Env, SrcSlot: s.Incarnation, DstSlot: "remote", Role: zaptx.Destination, Epoch: 1, Predecessor: strings.Repeat("a", 64), Nonce: strings.Repeat("b", 32)}
	if err := zaptx.Start(s.Root, "peer", h, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
		return zaptx.Slot{Env: s.Env, Local: s.Incarnation, Remote: "remote", Role: zaptx.Source, Peer: "peer"}, zaptx.History{GrantHash: h.Predecessor}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := Remove(s.Env); err == nil {
		t.Fatal("pending journal allowed removal")
	}
	if err := zaptx.Append(s.Root, tx, zaptx.Record{Phase: "aborted", Reason: "operator abort"}); err != nil {
		t.Fatal(err)
	}
	if err := Remove(s.Env); err != nil {
		t.Fatalf("completed journal prevented removal: %v", err)
	}
}

func TestSlotRemoveRetainsReplacementIndex(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newSlot(t)
	if err := Add(s); err != nil {
		t.Fatal(err)
	}
	controlLock, err := os.OpenFile(filepath.Join(s.Control, zapgate.ControlLockName), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = controlLock.Close() }()
	if err := lock.Lock(controlLock); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Remove(s.Env) }()
	// A restored index is not the record Remove originally loaded.
	index, err := amqhome.ZapSlotIndex(s.Env)
	if err != nil {
		t.Fatal(err)
	}
	replacement := newSlot(t)
	if err := os.WriteFile(index, mustJSON(t, indexEntry{Version: 1, Env: s.Env, Control: replacement.Control}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := lock.Unlock(controlLock); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("stale removal deleted a replacement index")
	}
	entry, err := readIndex(s.Env)
	if err != nil || entry.Control != replacement.Control {
		t.Fatalf("replacement index = %+v, %v", entry, err)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSlotRefusals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, Slot)
	}{
		{name: "moved root", prepare: func(t *testing.T, s Slot) {
			if err := os.Rename(s.Root, s.Root+"-moved"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(s.Root, 0700); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(s.Env); !errors.Is(err, ErrMoved) {
				t.Fatalf("load: %v, want %v", err, ErrMoved)
			}
		}},
		{name: "closed gate", prepare: func(t *testing.T, s Slot) {
			if err := zapgate.Pause(s.Root); err != nil {
				t.Fatal(err)
			}
			if err := Remove(s.Env); err == nil {
				t.Fatal("closed-gate remove succeeded")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			s := newSlot(t)
			if err := Add(s); err != nil {
				t.Fatal(err)
			}
			tc.prepare(t, s)
		})
	}
}
