package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestOwnerEvidenceLockCanonicalPathFailureStopsBeforeLock(t *testing.T) {
	rootPath := filepath.Join(t.TempDir(), "root")
	if err := fsq.EnsureRootDirs(rootPath); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(rootPath); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		run  func(*bool) error
	}{
		{name: "owner send", run: func(called *bool) error {
			return withOwnerSendEvidenceLocks(outgoingMessage{sourceFS: root}, func() error {
				*called = true
				return nil
			})
		}},
		{name: "handoff", run: func(called *bool) error {
			return deliverHandoffWithOwnerReferenceLock(
				outgoingMessage{deliveryFS: root, recipients: []string{thread.HumanHandle}},
				outgoingMessage{},
				func() error {
					*called = true
					return nil
				})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			err := tc.run(&called)
			if err == nil || !strings.Contains(err.Error(), "resolve owner evidence root") {
				t.Fatalf("canonical path failure = %v", err)
			}
			if called {
				t.Fatal("raw-path fallback reached the lock/delivery callback")
			}
		})
	}
}
