//go:build darwin || linux

package zapprocess

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// A current login service on another queue blocked the first plan after
// self-upgrade. The moving family's own lease must still block that plan.
func TestRemoteWriterAtFirstFence(t *testing.T) {
	for _, same := range []bool{false, true} {
		name := "other family"
		if same {
			name = "moving family"
		}
		t.Run(name, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			moving := filepath.Join(base, "moving")
			if err := zapgate.SlotAdd(moving, filepath.Join(base, "control"), "demo", "local"); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(base, "other")
			if same {
				root = moving
			}
			lease, err := zapgate.AcquireWriterLease(root)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Release()
			// Use a short socket path even under a long test directory.
			t.Chdir(base)
			rel := filepath.Base(root)
			if runtime.GOOS == "darwin" {
				state := filepath.Join(rel, "extensions", "remote")
				if err := os.MkdirAll(state, 0700); err != nil {
					t.Fatal(err)
				}
				listener, err := net.Listen("unix", filepath.Join(state, "endpoint.sock"))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = listener.Close() }()
			}
			created := time.Date(2026, 12, 13, 13, 0, 0, 0, time.Local)
			childName := "amq-remote"
			if runtime.GOOS == "linux" {
				childName = "exe"
			}
			// Linux reports the supervised /proc/self/exe child as "exe".
			listing := fmt.Sprintf("%d S Sun Dec 13 12:00:00 2026 amq-remote /bin/amq-remote up --root %s\n%d S Sun Dec 13 12:00:01 2026 %s /bin/amq-remote serve --root %s --me remote\n", os.Getpid()+1, root, os.Getpid(), childName, root)
			pair, err := parseProcessList([]byte(listing))
			if err != nil || len(pair) != 2 {
				t.Fatalf("pair: %v, %v", pair, err)
			}
			// Stub the supervisor identity only. Observe the real lease and family locks.
			scan := remoteScan{moving, func(up, serve process) bool { return up.pid == os.Getpid()+1 && holdsWriterLease(serve.pid, rel) }}
			err = checkWriters(pair, created, 0, scan)
			if same {
				var active *zapgate.WritersActiveError
				if !errors.As(err, &active) {
					t.Fatalf("want active writer on moving family, got %v", err)
				}
			} else if err != nil {
				t.Fatalf("unrelated leased service blocked plan: %v", err)
			}
		})
	}
}
