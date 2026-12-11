//go:build unix

package main

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
)

// peer show must name the surviving half of a partial pin: a trusted
// record with no peer file prints partial=trusted, the reverse prints
// partial=peer.
func TestPeerShowNamesSurvivingPartialHalf(t *testing.T) {
	bin := buildBridgeBinary(t)
	t.Run("trusted only", func(t *testing.T) {
		dir := newBridgeRoot(t, "local")
		ensureTrusted(t, dir, "remote")
		out, err := exec.Command(bin, "peer", "show", "--root", dir, "--host", "remote").CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "host=remote partial=trusted" {
			t.Fatalf("show = %q, err %v", out, err)
		}
	})
	t.Run("peer only", func(t *testing.T) {
		dir := newBridgeRoot(t, "local")
		ensureHostID(t, dir, "local")
		if err := ensurePeerAndTrust(t, dir, "remote", [32]byte{}); err != nil {
			t.Fatal(err)
		}
		if err := bridge.DeleteTrusted(dir, "remote"); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(bin, "peer", "show", "--root", dir, "--host", "remote").CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "host=remote partial=peer" {
			t.Fatalf("show = %q, err %v", out, err)
		}
	})
}
