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
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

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
