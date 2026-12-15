//go:build unix

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestOwnerEvidenceLocksUseCanonicalOrderForAliasedRoots(t *testing.T) {
	for _, mode := range []string{"owner send", "handoff"} {
		t.Run(mode, func(t *testing.T) {
			clearInstructionAgentMarkers(t)
			setOptionalEnv(t, envMe, "", false)
			base := t.TempDir()
			lowerPath := filepath.Join(base, "canonical", "a")
			higherPath := filepath.Join(base, "canonical", "b")
			for _, root := range []string{lowerPath, higherPath} {
				if err := runInit([]string{"--root", root, "--agents", "user"}); err != nil {
					t.Fatal(err)
				}
				enableInstructionCaptureForCLI(t, root)
			}
			lowerEvidence := writeInstructionCLICapture(t, lowerPath, "canonical-lower", "lower evidence\n", time.Now().UTC())
			higherEvidence := writeInstructionCLICapture(t, higherPath, "canonical-higher", "higher evidence\n", time.Now().UTC())
			aliasDir := filepath.Join(base, "aliases")
			if err := os.MkdirAll(aliasDir, 0o700); err != nil {
				t.Fatal(err)
			}
			lowerAlias := filepath.Join(aliasDir, "z")
			higherAlias := filepath.Join(aliasDir, "a")
			if err := os.Symlink(lowerPath, lowerAlias); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(higherPath, higherAlias); err != nil {
				t.Fatal(err)
			}
			lower := openDeliveryRootForCLITest(t, lowerAlias)
			higher := openDeliveryRootForCLITest(t, higherAlias)
			if higher.Base() >= lower.Base() {
				t.Fatalf("fixture raw order: %q >= %q", higher.Base(), lower.Base())
			}
			held, err := os.OpenFile(filepath.Join(lowerPath, "agents", "user", ".instruction-capture.lock"), os.O_RDWR|os.O_CREATE, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = held.Close() }()
			if ok, err := lock.TryLock(held); err != nil || !ok {
				t.Fatalf("hold canonical lower lock: %v %v", ok, err)
			}
			generationPath := filepath.Join(higherPath, "agents", "user", ".instruction-capture-generation")
			before, err := os.ReadFile(generationPath)
			if err != nil {
				t.Fatal(err)
			}
			called := false
			var callErr error
			if mode == "owner send" {
				callErr = withOwnerSendEvidenceLocks(outgoingMessage{
					me: thread.HumanHandle, sourceFS: higher, deliveryFS: lower,
					recipients: []string{thread.HumanHandle}, refs: []string{lowerEvidence.EventID},
				}, func() error {
					called = true
					return nil
				})
			} else {
				callErr = deliverHandoffWithOwnerReferenceLock(
					outgoingMessage{deliveryFS: lower, recipients: []string{thread.HumanHandle}, refs: []string{lowerEvidence.EventID}},
					outgoingMessage{deliveryFS: higher, recipients: []string{thread.HumanHandle}, refs: []string{higherEvidence.EventID}},
					func() error {
						called = true
						return nil
					})
			}
			if callErr == nil || !strings.Contains(callErr.Error(), "busy") {
				t.Fatalf("call with canonical lower lock held = %v", callErr)
			}
			if called {
				t.Fatal("delivery ran while the canonical lower lock was held")
			}
			after, err := os.ReadFile(generationPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != string(before) {
				t.Fatalf("higher root advanced before the canonical lower lock: %q -> %q", before, after)
			}
		})
	}
}
