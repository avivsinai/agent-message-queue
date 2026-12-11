package board

import (
	"strings"
	"testing"
)

func TestLabelKeyLossRotatesLabelsWithoutUnsaltedFallback(t *testing.T) {
	const raw = "/r/base-a#message-1"
	otherKey := []byte("abcdef0123456789abcdef0123456789")
	first := withLabelKeySnapshot(Snapshot{Messages: map[string]Message{raw: {Key: raw, ID: "message-1"}}}, testLabelKey)
	oldPublic := publicMessageKey(raw, testLabelKey)
	newPublic := publicMessageKey(raw, otherKey)
	if oldPublic == newPublic || newPublic == legacyPublicMessageKey(raw) {
		t.Fatal("key loss did not rotate the public label")
	}
	second := withLabelKeySnapshot(first, otherKey)
	if _, ok := second.ResolvePublicMessageKey(oldPublic); ok {
		t.Fatal("old HMAC value resolved after key loss")
	}
	if got, ok := second.ResolvePublicMessageKey(newPublic); !ok || got != raw {
		t.Fatalf("new HMAC value did not resolve: %q, %v", got, ok)
	}
	if got, ok := second.ResolvePublicMessageKey(raw); !ok || got != raw {
		t.Fatalf("raw private value did not survive key loss: %q, %v", got, ok)
	}
}

func TestLegacyPublicMessageIDRefusedWithRefreshInstruction(t *testing.T) {
	const raw = "/r/base-a#2026-12-10T00-00-00.000Z_pid1_cccccccc"
	state := withLabelKeySnapshot(Snapshot{Messages: map[string]Message{raw: {Key: raw, ID: "2026-12-10T00-00-00.000Z_pid1_cccccccc"}}}, testLabelKey)
	state.evidence = &messageSource{publicKeys: publicMessageKeyIndex(state.Messages, testLabelKey)}
	legacy := legacyPublicMessageKey(raw)
	current := publicMessageKey(raw, testLabelKey)
	if legacy == current {
		t.Fatal("test fixture did not change the public ID")
	}
	if _, ok := state.ResolvePublicMessageKey(legacy); ok {
		t.Fatal("legacy unsalted input resolved to a private record")
	}
	if err := state.PublicMessageKeyError(legacy); err == nil || err.Error() != "this ID is from an older board version; run amq-board --json to get the current one" {
		t.Fatalf("legacy error = %v", err)
	}
	if got, ok := state.ResolvePublicMessageKey(raw); !ok || got != raw {
		t.Fatalf("raw private key did not resolve: %q, %v", got, ok)
	}
	if got, ok := state.ResolvePublicMessageKey(current); !ok || got != raw {
		t.Fatalf("current public key did not resolve: %q, %v", got, ok)
	}
	if err := state.PublicMessageKeyError("0123456789ab#missing"); err == nil || !strings.Contains(err.Error(), "message not found") {
		t.Fatalf("unknown ID error = %v", err)
	}
}
