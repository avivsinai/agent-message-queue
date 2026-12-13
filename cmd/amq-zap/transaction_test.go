//go:build darwin || linux

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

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
