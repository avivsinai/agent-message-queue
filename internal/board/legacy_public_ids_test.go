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

func TestPublicEvidenceUnitIDUsesInstallKey(t *testing.T) {
	const rawID = "unit-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	bindings := []ModelAttachment{{Unit: EvidenceUnit{ID: rawID, MessageKey: "/r/base#message-1"}}}
	first := publicMessageAttachments(bindings, testLabelKey)
	if first[0].Unit.ID == rawID || !strings.HasPrefix(first[0].Unit.ID, "unit-v1-") {
		t.Fatalf("unsalted evidence unit reached public attachment: %+v", first[0].Unit)
	}
	other := publicMessageAttachments(bindings, []byte("abcdef0123456789abcdef0123456789"))
	if first[0].Unit.ID == other[0].Unit.ID {
		t.Fatal("different installs produced the same evidence unit ID")
	}
	again := publicMessageAttachments(first, testLabelKey)
	if again[0].Unit.ID != first[0].Unit.ID {
		t.Fatal("public evidence unit projection is not idempotent")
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
	state.Messages[legacy] = Message{Key: legacy, ID: "2026-12-10T00-00-00.000Z_pid1_cccccccc"}
	state.evidence.publicKeys = publicMessageKeyIndex(state.Messages, testLabelKey)
	store := Store{labelKey: testLabelKey}
	if _, err := store.verifyMessage(t.Context(), state.Messages, legacy, nil); err == nil || err.Error() != "this ID is from an older board version; run amq-board --json to get the current one" {
		t.Fatalf("legacy owner-path error = %v", err)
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
