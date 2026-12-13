//go:build darwin || linux

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// TestZapSlotLifecycle exercises registration through the real command
// boundary. Removal retains the root binding and leaves an empty JSON list.
func TestZapSlotLifecycle(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	root, workspace := filepath.Join(dir, "queue"), filepath.Join(dir, "workspace")
	mustOK(t, fsq.EnsureRootDirs(root))
	mustOK(t, os.Mkdir(workspace, 0700))
	args := []string{"slot", "add", "demo", "--root", root, "--workspace", workspace,
		"--control", filepath.Join(dir, "control"), "--peer", "remote", "--json"}
	if code := run(args); code != 0 {
		t.Fatalf("slot add: exit %d", code)
	}
	list := func() []zapslot.Slot {
		out, err := os.CreateTemp(t.TempDir(), "slots")
		mustOK(t, err)
		stdout := os.Stdout
		os.Stdout = out
		code := run([]string{"slot", "list", "--json"})
		os.Stdout = stdout
		mustOK(t, out.Close())
		var listed []zapslot.Slot
		raw, err := os.ReadFile(out.Name())
		mustOK(t, err)
		mustOK(t, json.Unmarshal(raw, &listed))
		if code != 0 {
			t.Fatalf("slot list: exit %d, %s", code, raw)
		}
		return listed
	}
	listed := list()
	if len(listed) != 1 || listed[0].Env != "demo" || listed[0].Root != root || listed[0].PeerHostID != "remote" {
		t.Fatalf("unexpected slots %+v", listed)
	}
	if code := run([]string{"slot", "remove", "demo", "--json"}); code != 0 {
		t.Fatalf("slot remove: exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(root, "meta", zapgate.MarkerName)); err != nil {
		t.Fatalf("slot remove removed the binding: %v", err)
	}
	if listed := list(); listed == nil || len(listed) != 0 {
		t.Fatalf("empty slot list = %#v, want non-nil empty slice", listed)
	}
}

func TestZapSlotInterruptedPublicationRetriesThroughCLI(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	root, workspace, control := filepath.Join(dir, "queue"), filepath.Join(dir, "workspace"), filepath.Join(dir, "control")
	mustOK(t, fsq.EnsureRootDirs(root))
	mustOK(t, os.Mkdir(workspace, 0700))
	identity, err := fsq.StableTreeIdentity(root)
	mustOK(t, err)
	stored := zapslot.Slot{Version: 1, Env: "demo", Root: root, RootIdentity: identity,
		Workspace: workspace, Control: control, PeerHostID: "remote", Incarnation: strings.Repeat("a", 32), Created: time.Now().UTC()}
	// The durable pre-commit records remain when host-index publication fails.
	raw, err := json.Marshal(stored)
	mustOK(t, err)
	_, err = fsq.WriteStateFile(control, zapslot.SlotFilename, raw, 0600)
	mustOK(t, err)
	marker, err := json.Marshal(zapgate.Marker{Env: stored.Env, Incarnation: stored.Incarnation, Control: control, RootPath: root, RootToken: identity})
	mustOK(t, err)
	mustOK(t, os.WriteFile(zapgate.BindingPath(root), marker, 0600))
	gate, err := json.Marshal(zapgate.Gate{State: zapgate.StateOpen, Env: stored.Env, Incarnation: stored.Incarnation})
	mustOK(t, err)
	mustOK(t, os.WriteFile(filepath.Join(control, zapgate.GateName), gate, 0600))
	if _, err := zapslot.Load(stored.Env); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("interrupted registry is visible: %v", err)
	}
	args := []string{"slot", "add", stored.Env, "--root", root, "--workspace", workspace,
		"--control", control, "--peer", stored.PeerHostID, "--json"}
	// run emits the committed durable record, not the fresh retry inputs.
	out, err := os.CreateTemp(t.TempDir(), "slot")
	mustOK(t, err)
	stdout := os.Stdout
	os.Stdout = out
	code := run(args)
	os.Stdout = stdout
	mustOK(t, out.Close())
	printed, err := os.ReadFile(out.Name())
	mustOK(t, err)
	if code != 0 {
		t.Fatalf("interrupted CLI retry: exit %d, output %s", code, printed)
	}
	var got zapslot.Slot
	mustOK(t, json.Unmarshal(printed, &got))
	if got != stored {
		t.Fatalf("CLI output = %+v; stored = %+v", got, stored)
	}
	got, err = zapslot.Load(stored.Env)
	if err != nil || got != stored {
		t.Fatalf("CLI retry = %+v, %v; stored = %+v", got, err, stored)
	}
}

func TestTransferCommandsGiveReadOnlyAdvice(t *testing.T) {
	dir := t.TempDir()
	root, control := filepath.Join(dir, "queue"), filepath.Join(dir, "control")
	mustOK(t, fsq.EnsureRootDirs(root))
	mustOK(t, zapgate.SlotAdd(root, control, "demo", "local"))
	tx := strings.Repeat("1", 32)
	h := zaptx.Hello{Proto: 1, Tx: tx,
		Env: "demo", SrcSlot: "local", DstSlot: "remote", Role: zaptx.Destination,
		Epoch: 1, Predecessor: strings.Repeat("a", 64), Nonce: strings.Repeat("b", 32),
	}
	mustOK(t, zaptx.Start(root, "peer", h, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
		return zaptx.Slot{Env: "demo", Local: "local", Remote: "remote", Role: zaptx.Source, Peer: "peer"}, zaptx.History{GrantHash: h.Predecessor}, nil
	}))
	before := tree(t, dir)
	for _, tc := range []struct{ command, next string }{
		{"status", "fence"},
		{"abort", "abort"},
		{"recover", "fence"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			args := []string{tc.command, "--root", root}
			if tc.command == "status" {
				args = append(args, "--tx")
			}
			out, err := os.CreateTemp(t.TempDir(), "result")
			mustOK(t, err)
			stdout := os.Stdout
			os.Stdout = out
			defer func() { os.Stdout = stdout }()
			code := run(append(args, tx, "--json"))
			mustOK(t, out.Close())
			raw, err := os.ReadFile(out.Name())
			mustOK(t, err)
			var got struct {
				Tx, Phase, Role, Gate, Next string
				Epoch                       uint64
				ReadOnly                    bool `json:"read_only"`
				CanAbort                    bool `json:"can_abort"`
			}
			mustOK(t, json.Unmarshal(raw, &got))
			if code != 0 || !got.ReadOnly || got.Next != tc.next {
				t.Fatalf("exit %d, output %s", code, raw)
			}
			if tc.command == "status" && (got.Tx != tx || got.Phase != "begin" || got.Role != "source" || got.Epoch != 1 || got.Gate != "open" || !got.CanAbort) {
				t.Fatalf("unexpected status %s", raw)
			}
			if !reflect.DeepEqual(tree(t, dir), before) {
				t.Fatal("inspection changed the slot")
			}
		})
	}
}
