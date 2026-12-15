//go:build unix

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Every spelling of two roots, at both lock sites, must take the same root
// first. The test never assumes which root that is: the order is physical
// identity, which a filesystem may assign in any order.
func TestOwnerEvidenceLocksAgreeAcrossAliasesAndSites(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		name := "a created first"
		if reverse {
			name = "b created first"
		}
		t.Run(name, func(t *testing.T) {
			testOwnerEvidenceLocksAgreeAcrossAliasesAndSites(t, reverse)
		})
	}
}

func testOwnerEvidenceLocksAgreeAcrossAliasesAndSites(t *testing.T, reverse bool) {
	clearInstructionAgentMarkers(t)
	setOptionalEnv(t, envMe, "", false)
	base := t.TempDir()
	aPath := filepath.Join(base, "canonical", "a")
	bPath := filepath.Join(base, "canonical", "b")
	if reverse {
		aPath, bPath = bPath, aPath
	}
	for _, root := range []string{aPath, bPath} {
		if err := runInit([]string{"--root", root, "--agents", "user"}); err != nil {
			t.Fatal(err)
		}
		enableInstructionCaptureForCLI(t, root)
	}
	aRef := writeInstructionCLICapture(t, aPath, "agree-a", "a evidence\n", time.Now().UTC()).EventID
	bRef := writeInstructionCLICapture(t, bPath, "agree-b", "b evidence\n", time.Now().UTC()).EventID
	aliasDir := filepath.Join(base, "aliases")
	if err := os.MkdirAll(aliasDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Raw alias order is the reverse of the plain path order.
	if err := os.Symlink(aPath, filepath.Join(aliasDir, "z")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bPath, filepath.Join(aliasDir, "a")); err != nil {
		t.Fatal(err)
	}
	spellings := map[string][2]string{
		"plain": {aPath, bPath},
		"alias": {filepath.Join(aliasDir, "z"), filepath.Join(aliasDir, "a")},
	}
	generation := func() string {
		data, err := os.ReadFile(filepath.Join(bPath, "agents", "user", ".instruction-capture-generation"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	// With a's lock held, b's generation advances only when b is locked first.
	bFirst := func(run func(a, b *fsq.DeliveryRoot) error, spelling [2]string) bool {
		a := openDeliveryRootForCLITest(t, spelling[0])
		b := openDeliveryRootForCLITest(t, spelling[1])
		held, err := os.OpenFile(filepath.Join(aPath, "agents", "user", ".instruction-capture.lock"), os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = held.Close() }()
		if ok, err := lock.TryLock(held); err != nil || !ok {
			t.Fatalf("hold a's lock: %v %v", ok, err)
		}
		before := generation()
		if err := run(a, b); err == nil || !strings.Contains(err.Error(), "busy") {
			t.Fatalf("call with a's lock held = %v", err)
		}
		return generation() != before
	}
	sites := map[string]func(a, b *fsq.DeliveryRoot) error{
		"owner send": func(a, b *fsq.DeliveryRoot) error {
			return withOwnerSendEvidenceLocks(outgoingMessage{me: thread.HumanHandle, sourceFS: b, deliveryFS: a,
				recipients: []string{thread.HumanHandle}, refs: []string{aRef}}, func() error { return nil })
		},
		"owner send, opposite direction": func(a, b *fsq.DeliveryRoot) error {
			return withOwnerSendEvidenceLocks(outgoingMessage{me: thread.HumanHandle, sourceFS: a, deliveryFS: b,
				recipients: []string{thread.HumanHandle}, refs: []string{bRef}}, func() error { return nil })
		},
		"handoff": func(a, b *fsq.DeliveryRoot) error {
			return deliverHandoffWithOwnerReferenceLock(
				outgoingMessage{deliveryFS: a, recipients: []string{thread.HumanHandle}, refs: []string{aRef}},
				outgoingMessage{deliveryFS: b, recipients: []string{thread.HumanHandle}, refs: []string{bRef}},
				func() error { return nil })
		},
	}
	seen := map[bool][]string{}
	for siteName, run := range sites {
		for spellingName, spelling := range spellings {
			first := bFirst(run, spelling)
			seen[first] = append(seen[first], siteName+"/"+spellingName)
		}
	}
	if len(seen) != 1 {
		t.Fatalf("lock order differs: b first in %v, a first in %v", seen[true], seen[false])
	}
}
