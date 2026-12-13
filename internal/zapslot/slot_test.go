package zapslot

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func newSlot(t *testing.T) Slot {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "root")
	workspace := filepath.Join(base, "workspace")
	for _, path := range []string{root, workspace} {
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
	if runtime.GOOS == "windows" {
		t.Skip("zap slots are Unix-only")
	}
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

func TestSlotRefusals(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("zap slots are Unix-only")
	}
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
