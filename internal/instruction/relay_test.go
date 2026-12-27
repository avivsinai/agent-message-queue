package instruction

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/route"
)

// A relay of a promoted capture carries the record's exact words, refers to
// the record, and names its source queue by identity. A retry later keeps the
// ID suffix, so either allowed sender finds the first relay by suffix.
func TestBuildRelayCarriesThePromotedRecord(t *testing.T) {
	rootPath, root, action := capturedSessionInstruction(t)
	if _, _, _, err := Apply(root, action); err != nil {
		t.Fatal(err)
	}
	record, err := Lookup(root, "", action.InstructionID)
	if err != nil {
		t.Fatal(err)
	}
	targetPath := filepath.Join(filepath.Dir(rootPath), "ops")
	if err := fsq.EnsureRootDirs(targetPath); err != nil {
		t.Fatal(err)
	}
	sourceID, err := (route.Walker{}).TreeIdentityToken(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	targetID, err := (route.Walker{}).TreeIdentityToken(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	to := RelayRoute{SourceSession: "demo", SourceRootID: sourceID, TargetSession: "ops", TargetRootID: targetID, Recipient: "coordinator"}
	now := time.Date(2026, 12, 9, 19, 0, 0, 0, time.FixedZone("east", 2*3600))

	relay, err := BuildRelay(record, to, "lead", now)
	if err != nil {
		t.Fatal(err)
	}
	suffix := RelaySuffix(sourceID, record.MessageID, targetID, "coordinator")
	header := relay.Header
	if header.ID != "2026-12-09T17-00-00.000Z"+suffix || header.From != "lead" || !reflect.DeepEqual(header.To, []string{"coordinator"}) ||
		header.Thread != "p2p/demo:lead__ops:coordinator" || header.Created != "2026-12-09T17:00:00Z" ||
		!reflect.DeepEqual(header.Refs, []string{record.MessageID}) || header.Kind != format.KindEvent ||
		header.Priority != format.PriorityNormal || header.Notify != format.NotifyPassive {
		t.Fatalf("relay header = %#v", header)
	}

	data, err := relay.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := format.ParseMessage(data)
	if err != nil {
		t.Fatal(err)
	}
	wantContext := map[string]any{RelayContext: map[string]any{
		"schema": float64(1), "source_session": "demo", "source_root_id": sourceID, "message_id": record.MessageID}}
	if stored.Body != record.Words || record.Words != "complete the exact owner instruction\n" ||
		!reflect.DeepEqual(stored.Header.Context, wantContext) {
		t.Fatalf("stored relay = %q, %#v", stored.Body, stored.Header.Context)
	}

	retry, err := BuildRelay(record, to, "user", now.Add(time.Hour))
	if err != nil || retry.Header.ID != "2026-12-09T18-00-00.000Z"+suffix {
		t.Fatalf("retry ID = %q, %v", retry.Header.ID, err)
	}
}

// The suffix is part of the relay format: a writer and a reader of different
// releases must compute the same value, and each input must change it. A queue
// keeps its suffix when a mount gives it another device number.
func TestRelaySuffixIsFixedForItsInputs(t *testing.T) {
	inputs := [4]string{"v1:darwin:1000010:3e9", "2026-12-09T18-00-00.000Z_pid1_abcd1234", "v1:darwin:1000010:3ea", "coordinator"}
	got := RelaySuffix(inputs[0], inputs[1], inputs[2], inputs[3])
	if got != "_relay_5d0d0aa00a28025e54d4257d08ad47db" {
		t.Fatalf("suffix = %q", got)
	}
	remounted := RelaySuffix("v1:darwin:1000011:3e9", inputs[1], "v1:darwin:1000012:3ea", inputs[3])
	if remounted != got {
		t.Fatalf("suffix after a remount = %q, want %q", remounted, got)
	}
	for i, other := range []string{"v1:darwin:1000010:3eb", inputs[1] + "x", "v1:darwin:1000010:3eb", inputs[3] + "x"} {
		changed := inputs
		changed[i] = other
		if RelaySuffix(changed[0], changed[1], changed[2], changed[3]) == got {
			t.Fatalf("input %d does not change the suffix", i)
		}
	}
}

// Without a stable identity of both queues, a suffix could match a relay
// between other queues, so no relay is built.
func TestBuildRelayRefusesAQueueWithoutStableIdentity(t *testing.T) {
	valid, err := (route.Walker{}).TreeIdentityToken(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, to := range []RelayRoute{
		{SourceSession: "demo", SourceRootID: "", TargetSession: "ops", TargetRootID: valid, Recipient: "coordinator"},
		{SourceSession: "demo", SourceRootID: valid, TargetSession: "ops", TargetRootID: t.TempDir(), Recipient: "coordinator"},
	} {
		if relay, err := BuildRelay(Record{MessageID: "id", Words: "words"}, to, "lead", time.Now()); err == nil {
			t.Fatalf("relay without a stable queue identity = %#v", relay.Header)
		}
	}
}
