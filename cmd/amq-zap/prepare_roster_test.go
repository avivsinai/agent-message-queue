//go:build darwin || linux

package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
)

func TestVerifyRosterLineageRequiresSameFamily(t *testing.T) {
	slot := destinationSlot(t)
	b, err := fsq.OpenDeliveryRoot(slot.Root, mustSnapshot(t, slot.Root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	local := []byte(`{"version":1,"created_utc":"2026-01-01T00:00:00Z","agents":["alice"]}`)
	incoming := []byte(`{"version":1,"created_utc":"2026-01-01T00:00:00Z","agents":["bob"]}`)
	put(t, slot.Root+"/meta/config.json", local)
	archive := buildRootArchive(t, slot.Env, "aabbccddeeff00112233445566778899", map[string][]byte{"meta/config.json": incoming})
	parked, _, err := zapstate.Read(bytes.NewReader(buildRootArchive(t, slot.Env, "aabbccddeeff00112233445566778899", map[string][]byte{"meta/config.json": local})), nil, zapstate.Classify)
	if err != nil {
		t.Fatal(err)
	}
	incomingManifest, _, err := zapstate.Read(bytes.NewReader(archive), nil, zapstate.Classify)
	if err != nil {
		t.Fatal(err)
	}
	path := t.TempDir() + "/root.tar"
	put(t, path, archive)
	if err := verifyRosterLineage(b, path, parked, incomingManifest); err != nil {
		t.Fatal(err)
	}
	other := bytes.Replace(incoming, []byte("2026-01-01"), []byte("2027-01-01"), 1)
	otherArchive := buildRootArchive(t, slot.Env, "aabbccddeeff00112233445566778899", map[string][]byte{"meta/config.json": other})
	otherManifest, _, err := zapstate.Read(bytes.NewReader(otherArchive), nil, zapstate.Classify)
	if err != nil {
		t.Fatal(err)
	}
	put(t, path, otherArchive)
	if err := verifyRosterLineage(b, path, parked, otherManifest); err == nil || !strings.Contains(err.Error(), "PARKED_DIVERGED") {
		t.Fatalf("different family error = %v", err)
	}
}
