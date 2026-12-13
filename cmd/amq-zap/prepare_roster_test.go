//go:build darwin || linux

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
)

func TestMergeRosterPreservesLocalMetadata(t *testing.T) {
	local := []byte(`{"version":1,"created_utc":"2026-01-01T00:00:00Z","agents":["alice","bob"]}`)
	incoming := []byte(`{"version":1,"created_utc":"2027-01-01T00:00:00Z","agents":["bob","carol"]}`)
	merged, err := mergeRoster(local, incoming)
	if err != nil {
		t.Fatal(err)
	}
	want := []byte("{\n  \"agents\": [\n    \"alice\",\n    \"bob\",\n    \"carol\"\n  ],\n  \"created_utc\": \"2026-01-01T00:00:00Z\",\n  \"version\": 1\n}\n")
	if !bytes.Equal(merged, want) {
		t.Fatalf("merged roster\nwant %s\ngot  %s", want, merged)
	}
}

func TestMergeRosterRefusesPortablePolicy(t *testing.T) {
	_, err := mergeRoster([]byte(`{"version":1,"created_utc":"2026-01-01T00:00:00Z","agents":["alice"]}`), []byte(`{"version":1,"created_utc":"2026-01-01T00:00:00Z","agents":[],"policy":{}}`))
	if err == nil {
		t.Fatal("portable policy was silently accepted")
	}
}

func TestBuildRootPlanStagesMergedRoster(t *testing.T) {
	slot := destinationSlot(t)
	b, err := fsq.OpenDeliveryRoot(slot.Root, mustSnapshot(t, slot.Root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	c, err := fsq.OpenDeliveryRoot(slot.Control, mustSnapshot(t, slot.Control))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	local := []byte(`{"version":1,"created_utc":"2026-01-01T00:00:00Z","agents":["alice"]}`)
	incoming := []byte(`{"version":1,"created_utc":"2027-01-01T00:00:00Z","agents":["alice","bob"]}`)
	put(t, filepath.Join(slot.Root, "meta/config.json"), local)
	parked, _, err := zapstate.Read(bytes.NewReader(buildRootArchive(t, slot.Env, "aabbccddeeff00112233445566778899", map[string][]byte{"meta/config.json": local})), nil)
	if err != nil {
		t.Fatal(err)
	}
	archive := buildRootArchive(t, slot.Env, "aabbccddeeff00112233445566778899", map[string][]byte{"meta/config.json": incoming})
	incomingManifest, _, err := zapstate.Read(bytes.NewReader(archive), nil)
	if err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "root.tar")
	put(t, archivePath, archive)
	id := prepareIdentity{Tx: "00112233445566778899aabbccddeeff", Digest: strings.Repeat("0", 64), Nonce: strings.Repeat("f", 32), Epoch: 1}
	plan, err := buildRootPlan(b, c, id, parked, incomingManifest, archivePath)
	if err != nil {
		t.Fatal(err)
	}
	staged, err := os.ReadFile(filepath.Join(slot.Root, plan.Entries[0].Stage))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := zapstate.Roster(staged)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CreatedUTC != "2026-01-01T00:00:00Z" || !reflect.DeepEqual(cfg.Agents, []string{"alice", "bob"}) {
		t.Fatalf("staged roster = %+v", cfg)
	}
}
